package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

const (
	maxSpillDiskBytes = 16 * 1024 * 1024 // hard 16 MiB cap per spill file
	maxRetainedSpills = 16               // bounded retention to avoid /tmp exhaustion
)

var (
	spillMu    sync.Mutex
	spillFiles []string
)

func registerSpillFile(path string) {
	if path == "" {
		return
	}
	spillMu.Lock()
	spillFiles = append(spillFiles, path)
	for len(spillFiles) > maxRetainedSpills {
		old := spillFiles[0]
		spillFiles = spillFiles[1:]
		_ = os.Remove(old)
	}
	spillMu.Unlock()
}

// CleanupSpillFiles removes temporary spill log files created by truncated shell commands.
func CleanupSpillFiles() {
	spillMu.Lock()
	paths := append([]string(nil), spillFiles...)
	spillFiles = nil
	spillMu.Unlock()
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// Register adds shell, interactive session, and process management tools to the MCP server.
func Register(srv *mcp.Server, deps tools.Dependencies) {
	mgr := newSessionManager()
	if deps.Tracker != nil {
		deps.Tracker.RegisterCleanup(CleanupSpillFiles)
		deps.Tracker.RegisterCleanup(mgr.Close)
	}
	registerShellExec(srv, deps, mgr)
	registerInteractiveSessions(srv, deps, mgr)
	registerProcessList(srv, deps)
	registerProcessKill(srv, deps)
}

type shellExecInput struct {
	Command    string            `json:"command" jsonschema:"The shell command to execute on the host computer"`
	Shell      string            `json:"shell,omitempty" jsonschema:"Optional shell to use: powershell (default on Windows), pwsh, cmd, or sh"`
	Cwd        string            `json:"cwd,omitempty" jsonschema:"Optional working directory for the command"`
	TimeoutSec int               `json:"timeout_sec,omitempty" jsonschema:"Optional execution timeout in seconds (default from config, max 600)"`
	WaitMs     int               `json:"wait_ms,omitempty" jsonschema:"Optional initial wait budget in milliseconds before returning still_running with a session_id and cursor for continuation via shell_session_send (0 waits until completion or timeout_sec)"`
	Env        map[string]string `json:"env,omitempty" jsonschema:"Optional extra environment variables to inject"`
}

type shellExecOutput struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	TimedOut        bool   `json:"timed_out"`
	StillRunning    bool   `json:"still_running,omitempty"`
	Status          string `json:"status,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	Cursor          int64  `json:"cursor,omitempty"`
	Truncated       bool   `json:"truncated,omitempty"`
	FullOutputLog   string `json:"full_output_log,omitempty"`
	StderrOutputLog string `json:"stderr_output_log,omitempty"`
	DurationMs      int64  `json:"duration_ms"`
}

func registerShellExec(srv *mcp.Server, deps tools.Dependencies, mgr *sessionManager) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "shell_exec",
		Title:       "Execute Shell Command",
		Description: "Execute a command in PowerShell, cmd, or sh on the host computer and return stdout, stderr, and exit code. Emits periodic notifications/progress heartbeats during long runs, supports optional wait_ms to hand off long commands with still_running + session_id + cursor for shell_session_send continuation, and cleans up entire child process trees on cancellation.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Execute Shell Command",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			IdempotentHint:  false,
			OpenWorldHint:   tools.BoolPtr(true),
		},
	}, func(ctx context.Context, in shellExecInput) (shellExecOutput, error) {
		var out shellExecOutput
		if strings.TrimSpace(in.Command) == "" {
			return out, errors.New("command is required")
		}
		if err := deps.Policy.CheckCommand(in.Command); err != nil {
			return out, err
		}
		if err := deps.Policy.CheckEnv(in.Env); err != nil {
			return out, err
		}
		if in.Cwd != "" {
			if err := deps.Policy.CheckPath(in.Cwd, false); err != nil {
				return out, err
			}
		}

		timeoutSec := in.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = deps.Policy.Config().DefaultShellTimeoutSec
		}
		if timeoutSec > 600 {
			timeoutSec = 600
		}

		if in.WaitMs < 0 {
			return out, errors.New("wait_ms must be >= 0")
		}
		if in.WaitMs > 0 {
			return runShellExecWithWaitBudget(ctx, deps, mgr, in, timeoutSec)
		}

		execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		defer cancel()

		bin, args := resolveShell(in.Shell, in.Command)
		cmd := exec.Command(bin, args...)
		configureProcessGroup(cmd)
		if in.Cwd != "" {
			cmd.Dir = in.Cwd
		}
		if len(in.Env) > 0 {
			env := os.Environ()
			for k, v := range in.Env {
				env = append(env, k+"="+v)
			}
			cmd.Env = env
		}

		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			return out, fmt.Errorf("stdout pipe: %w", err)
		}
		stderrPipe, err := cmd.StderrPipe()
		if err != nil {
			return out, fmt.Errorf("stderr pipe: %w", err)
		}

		start := time.Now()
		if err := cmd.Start(); err != nil {
			return out, fmt.Errorf("failed to start shell %q: %w", bin, err)
		}

		// Wrap child in a Win32 Job Object (or Unix process group) so cancel/timeout kills the entire build tree.
		pg := attachProcessGroup(cmd)
		defer pg.Close()

		stopKill := context.AfterFunc(execCtx, func() {
			pg.Kill()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		})

		maxBytes := deps.Policy.Config().MaxOutputBytes
		stdoutCap := newBoundedStream(maxBytes, "stdout")
		stderrCap := newBoundedStream(max(maxBytes/2, 1024), "stderr")
		var tailMu sync.Mutex
		var lastLine string
		var lineCount int

		tools.ReportProgress(ctx, 0, 0, "Started: "+summarizeCommand(in.Command))

		pump := func(r io.Reader, dst *boundedStream) {
			buf := make([]byte, 8192)
			for {
				n, readErr := r.Read(buf)
				if n > 0 {
					chunk := buf[:n]
					dst.Write(chunk)
					if clean := latestCleanLine(chunk); clean != "" {
						tailMu.Lock()
						lastLine = clean
						lineCount++
						tailMu.Unlock()
					}
				}
				if readErr != nil {
					return
				}
			}
		}

		var pumpWG sync.WaitGroup
		pumpWG.Add(2)
		go func() {
			defer pumpWG.Done()
			pump(stdoutPipe, stdoutCap)
		}()
		go func() {
			defer pumpWG.Done()
			pump(stderrPipe, stderrCap)
		}()

		// Periodic live progress heartbeat over MCP notifications/progress (default 30s, configurable).
		hbInterval := tools.EffectiveProgressHeartbeatInterval(deps.ProgressHeartbeatInterval)
		progressDone := make(chan struct{})
		var progressWG sync.WaitGroup
		progressWG.Add(1)
		go func() {
			defer progressWG.Done()
			ticker := time.NewTicker(hbInterval)
			defer ticker.Stop()
			step := 1.0
			for {
				select {
				case <-progressDone:
					return
				case <-ticker.C:
					tailMu.Lock()
					msg := lastLine
					tailMu.Unlock()
					if msg == "" {
						msg = fmt.Sprintf("Running (%s)...", time.Since(start).Round(time.Second))
					}
					tools.ReportProgress(ctx, step, 0, msg)
					step++
				}
			}
		}()

		pumpWG.Wait()
		waitErr := cmd.Wait()
		stopKill()
		pg.Close()
		close(progressDone)
		progressWG.Wait()
		out.DurationMs = time.Since(start).Milliseconds()

		// Emit final completion progress update.
		tailMu.Lock()
		finalLine := lastLine
		tailMu.Unlock()
		if finalLine == "" {
			finalLine = fmt.Sprintf("Completed in %dms", out.DurationMs)
		}
		tools.ReportProgress(ctx, float64(max(lineCount, 1)), 0, finalLine)

		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			out.TimedOut = true
			out.ExitCode = -1
			out.Status = "timed_out"
		} else if errors.Is(execCtx.Err(), context.Canceled) {
			stdoutCap.Close()
			stderrCap.Close()
			return out, context.Canceled
		} else if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				out.ExitCode = exitErr.ExitCode()
				out.Status = "completed"
			} else {
				stdoutCap.Close()
				stderrCap.Close()
				return out, fmt.Errorf("shell %q failed: %w", bin, waitErr)
			}
		} else {
			out.Status = "completed"
		}

		stdoutStr, trunc1, log1 := stdoutCap.Finalize()
		stderrStr, trunc2, log2 := stderrCap.Finalize()
		out.Stdout = stdoutStr
		out.Stderr = stderrStr
		out.Truncated = trunc1 || trunc2
		if log1 != "" {
			out.FullOutputLog = log1
		}
		if log2 != "" {
			if out.FullOutputLog == "" {
				out.FullOutputLog = log2
			}
			out.StderrOutputLog = log2
		}

		return out, nil
	})
}

func runShellExecWithWaitBudget(
	ctx context.Context,
	deps tools.Dependencies,
	mgr *sessionManager,
	in shellExecInput,
	timeoutSec int,
) (shellExecOutput, error) {
	var out shellExecOutput
	waitMs := in.WaitMs
	maxWait := timeoutSec * 1000
	if waitMs > maxWait {
		waitMs = maxWait
	}

	bin, args := resolveShell(in.Shell, in.Command)
	cmd := exec.Command(bin, args...)
	configureProcessGroup(cmd)
	if in.Cwd != "" {
		cmd.Dir = in.Cwd
	}
	if len(in.Env) > 0 {
		env := os.Environ()
		for k, v := range in.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return out, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return out, fmt.Errorf("stderr pipe: %w", err)
	}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return out, fmt.Errorf("failed to start shell %q: %w", bin, err)
	}

	pg := attachProcessGroup(cmd)
	execCtx, execCancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)

	sess := &interactiveSession{
		id:          newSessionID(),
		shellName:   bin,
		cmd:         cmd,
		pg:          pg,
		doneCh:      make(chan struct{}),
		cancelExec:  execCancel,
		stdinClosed: true,
	}

	stopKill := context.AfterFunc(execCtx, func() {
		pg.Kill()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})

	var pumps sync.WaitGroup
	pumps.Add(2)
	go func() {
		defer pumps.Done()
		sess.pumpStream(stdoutPipe, "stdout")
	}()
	go func() {
		defer pumps.Done()
		sess.pumpStream(stderrPipe, "stderr")
	}()
	go func() {
		pumps.Wait()
		waitErr := cmd.Wait()
		timedOut := errors.Is(execCtx.Err(), context.DeadlineExceeded)
		stopKill()
		if sess.pg != nil {
			sess.pg.Close()
		}
		sess.markExited(waitErr, timedOut)
		close(sess.doneCh)
		execCancel()
	}()

	tools.ReportProgress(ctx, 0, 0, "Started: "+summarizeCommand(in.Command))

	hbInterval := tools.EffectiveProgressHeartbeatInterval(deps.ProgressHeartbeatInterval)
	waitTimer := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
	defer waitTimer.Stop()
	hbTicker := time.NewTicker(hbInterval)
	defer hbTicker.Stop()

	maxBytes := deps.Policy.Config().MaxOutputBytes
	hbStep := 1.0

	for {
		select {
		case <-sess.doneCh:
			res, err := finalizeCompletedWaitBudgetExec(sess, execCtx, bin, start, maxBytes)
			if err != nil {
				return out, err
			}
			tools.ReportProgress(ctx, hbStep, 0, fmt.Sprintf("Completed in %dms", res.DurationMs))
			return res, nil

		case <-ctx.Done():
			_ = sess.close()
			<-sess.doneCh
			return out, ctx.Err()

		case <-hbTicker.C:
			line, totalBytes := sess.progressSnapshot()
			msg := line
			if msg == "" {
				msg = fmt.Sprintf("Running (%s, %d bytes)...", time.Since(start).Round(time.Millisecond), totalBytes)
			}
			tools.ReportProgress(ctx, hbStep, 0, msg)
			hbStep++

		case <-waitTimer.C:
			if err := mgr.registerExisting(sess); err != nil {
				_ = sess.close()
				<-sess.doneCh
				return out, err
			}

			sess.mu.Lock()
			if sess.exited {
				// Command finished just as waitTimer fired; clean up and share completion path.
				sess.mu.Unlock()
				mgr.remove(sess.id)

				res, err := finalizeCompletedWaitBudgetExec(sess, execCtx, bin, start, maxBytes)
				if err != nil {
					return out, err
				}
				tools.ReportProgress(ctx, hbStep, 0, fmt.Sprintf("Completed in %dms", res.DurationMs))
				return res, nil
			}
			sess.promoted = true
			cursor := sess.totalBytes
			sess.readCursor = cursor
			rawOut := sess.initStdout.String()
			rawErr := sess.initStderr.String()
			initTrunc := sess.initTruncated
			sess.initStdout.Reset()
			sess.initStderr.Reset()
			sess.mu.Unlock()

			out.DurationMs = time.Since(start).Milliseconds()
			out.StillRunning = true
			out.Status = "still_running"
			out.SessionID = sess.id
			out.Cursor = cursor
			stdoutStr, trunc1, log1 := truncateOutput(rawOut, maxBytes, "stdout")
			stderrStr, trunc2, log2 := truncateOutput(rawErr, max(maxBytes/2, 1024), "stderr")
			out.Stdout = stdoutStr
			out.Stderr = stderrStr
			out.Truncated = trunc1 || trunc2 || initTrunc
			if log1 != "" {
				out.FullOutputLog = log1
			}
			if log2 != "" {
				if out.FullOutputLog == "" {
					out.FullOutputLog = log2
				}
				out.StderrOutputLog = log2
			}
			tools.ReportProgress(ctx, hbStep, 0, fmt.Sprintf("Still running (session=%s, cursor=%d)", sess.id, cursor))
			return out, nil
		}
	}
}

func finalizeCompletedWaitBudgetExec(
	sess *interactiveSession,
	execCtx context.Context,
	bin string,
	start time.Time,
	maxBytes int,
) (shellExecOutput, error) {
	var out shellExecOutput
	out.DurationMs = time.Since(start).Milliseconds()

	sess.mu.Lock()
	rawOut := sess.initStdout.String()
	rawErr := sess.initStderr.String()
	initTrunc := sess.initTruncated
	exitCode := sess.exitCode
	waitErr := sess.exitErr
	sess.mu.Unlock()

	stdoutStr, trunc1, log1 := truncateOutput(rawOut, maxBytes, "stdout")
	stderrStr, trunc2, log2 := truncateOutput(rawErr, max(maxBytes/2, 1024), "stderr")
	out.Stdout = stdoutStr
	out.Stderr = stderrStr
	out.Truncated = trunc1 || trunc2 || initTrunc
	if log1 != "" {
		out.FullOutputLog = log1
	}
	if log2 != "" {
		if out.FullOutputLog == "" {
			out.FullOutputLog = log2
		}
		out.StderrOutputLog = log2
	}

	if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
		out.TimedOut = true
		out.ExitCode = -1
		out.Status = "timed_out"
	} else if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			out.ExitCode = exitErr.ExitCode()
			out.Status = "completed"
		} else {
			return out, fmt.Errorf("shell %q failed: %w", bin, waitErr)
		}
	} else {
		out.ExitCode = exitCode
		out.Status = "completed"
	}
	return out, nil
}

// boundedStream captures command output in bounded RAM (at most maxBytes head + maxBytes/3 tail),
// spilling overflow up to maxSpillDiskBytes to a secure O_EXCL temp file so runaway commands
// cannot OOM the daemon or fill /tmp.
type boundedStream struct {
	maxBytes    int
	headCap     int
	tailCap     int
	label       string
	buf         bytes.Buffer // holds up to maxBytes before truncation starts
	truncated   bool
	head        []byte
	tail        []byte
	totalBytes  int64
	spillFile   *os.File
	spillPath   string
	spillBytes  int64
	spillClosed bool
}

func newBoundedStream(maxBytes int, label string) *boundedStream {
	if maxBytes <= 0 {
		maxBytes = 32768
	}
	headCap := maxBytes * 2 / 3
	tailCap := maxBytes - headCap
	if headCap < 1 {
		headCap = maxBytes
		tailCap = 0
	}
	return &boundedStream{
		maxBytes: maxBytes,
		headCap:  headCap,
		tailCap:  tailCap,
		label:    label,
	}
}

func (b *boundedStream) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	b.totalBytes += int64(len(p))

	if !b.truncated {
		if b.buf.Len()+len(p) <= b.maxBytes {
			_, _ = b.buf.Write(p)
			return
		}
		// Transition to bounded head+tail+spill mode once maxBytes is exceeded.
		b.truncated = true
		existing := append([]byte(nil), b.buf.Bytes()...)
		b.buf.Reset()

		// Save head snapshot.
		if len(existing) >= b.headCap {
			b.head = append([]byte(nil), existing[:b.headCap]...)
		} else {
			b.head = append([]byte(nil), existing...)
			need := b.headCap - len(b.head)
			take := min(need, len(p))
			b.head = append(b.head, p[:take]...)
		}

		// Initialize rolling tail.
		b.appendTail(existing)
		b.appendTail(p)

		// Open secure spill file (O_CREATE|O_EXCL, mode 0600) and flush existing+p up to cap.
		if f, err := os.CreateTemp("", "harmony-mcp-"+b.label+"-*.log"); err == nil {
			_ = f.Chmod(0o600)
			b.spillFile = f
			b.spillPath = f.Name()
			registerSpillFile(b.spillPath)
			b.writeSpill(existing)
			b.writeSpill(p)
		}
		return
	}

	if len(b.head) < b.headCap {
		need := b.headCap - len(b.head)
		take := min(need, len(p))
		b.head = append(b.head, p[:take]...)
	}
	b.appendTail(p)
	b.writeSpill(p)
}

func (b *boundedStream) appendTail(p []byte) {
	if b.tailCap <= 0 || len(p) == 0 {
		return
	}
	if len(p) >= b.tailCap {
		b.tail = append(b.tail[:0], p[len(p)-b.tailCap:]...)
		return
	}
	overflow := len(b.tail) + len(p) - b.tailCap
	if overflow > 0 {
		copy(b.tail, b.tail[overflow:])
		b.tail = b.tail[:len(b.tail)-overflow]
	}
	b.tail = append(b.tail, p...)
}

func (b *boundedStream) writeSpill(p []byte) {
	if b.spillFile == nil || b.spillBytes >= maxSpillDiskBytes || len(p) == 0 {
		return
	}
	rem := maxSpillDiskBytes - b.spillBytes
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	if n, err := b.spillFile.Write(p); err == nil {
		b.spillBytes += int64(n)
	}
}

func (b *boundedStream) Close() {
	if b.spillFile != nil && !b.spillClosed {
		_ = b.spillFile.Close()
		b.spillClosed = true
	}
}

func (b *boundedStream) Finalize() (trimmed string, truncated bool, spillPath string) {
	b.Close()
	if !b.truncated {
		return b.buf.String(), false, ""
	}
	headStr := trimUTF8Prefix(string(b.head), len(b.head))
	tailStr := trimUTF8Suffix(string(b.tail), len(b.tail))
	dropped := b.totalBytes - int64(b.maxBytes)
	if dropped < 0 {
		dropped = 0
	}
	msg := fmt.Sprintf("\n\n... [truncated %d bytes; full output saved to %s] ...\n\n", dropped, b.spillPath)
	return headStr + msg + tailStr, true, b.spillPath
}

func trimUTF8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) > maxBytes {
		s = s[:maxBytes]
	}
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		if r == utf8.RuneError && size == 1 {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

func trimUTF8Suffix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) > maxBytes {
		s = s[len(s)-maxBytes:]
	}
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

func summarizeCommand(cmd string) string {
	s := strings.Join(strings.Fields(cmd), " ")
	if len(s) > 80 {
		return policy.TruncateUTF8Bytes(s, 77, "...")
	}
	return s
}

// cleanProgressLine trims whitespace/CR and drops PowerShell 5.1 CLIXML noise from progress lines.
func cleanProgressLine(line string) string {
	s := strings.TrimSpace(line)
	if idx := strings.LastIndex(s, "\r"); idx >= 0 {
		s = strings.TrimSpace(s[idx+1:])
	}
	if s == "" || strings.HasPrefix(s, "#< CLIXML") || strings.HasPrefix(s, "<Objs ") {
		return ""
	}
	if len(s) > 160 {
		s = policy.TruncateUTF8Bytes(s, 157, "...")
	}
	return s
}

// lookPwsh caches the PowerShell 7 lookup so repeat shell_exec calls avoid repeated PATH scans.
var lookPwsh = sync.OnceValue(func() string {
	p, err := exec.LookPath("pwsh")
	if err != nil {
		return ""
	}
	return p
})

func resolveShell(requested, command string) (string, []string) {
	req := strings.ToLower(strings.TrimSpace(requested))
	if runtime.GOOS == "windows" {
		switch req {
		case "cmd", "cmd.exe":
			return "cmd.exe", []string{"/C", command}
		case "pwsh":
			if p := lookPwsh(); p != "" {
				return p, []string{"-NoProfile", "-NonInteractive", "-Command", command}
			}
			return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-Command", command}
		default:
			if p := lookPwsh(); p != "" && req == "" {
				return p, []string{"-NoProfile", "-NonInteractive", "-Command", command}
			}
			return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-Command", command}
		}
	}
	switch req {
	case "bash":
		return "bash", []string{"-c", command}
	case "zsh":
		return "zsh", []string{"-c", command}
	default:
		return "sh", []string{"-c", command}
	}
}

func truncateOutput(s string, maxBytes int, label string) (trimmed string, truncated bool, spillPath string) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false, ""
	}
	if f, err := os.CreateTemp("", "harmony-mcp-"+label+"-*.log"); err == nil {
		_ = f.Chmod(0o600)
		data := []byte(s)
		if len(data) > maxSpillDiskBytes {
			data = data[:maxSpillDiskBytes]
		}
		_, _ = f.Write(data)
		_ = f.Close()
		spillPath = f.Name()
		registerSpillFile(spillPath)
	}
	headLen := maxBytes * 2 / 3
	tailLen := maxBytes / 3
	head := trimUTF8Prefix(s, headLen)
	tail := trimUTF8Suffix(s, tailLen)
	msg := fmt.Sprintf("\n\n... [truncated %d bytes; full output saved to %s] ...\n\n", len(s)-maxBytes, spillPath)
	return head + msg + tail, true, spillPath
}

func truncateInlineOutput(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s, false
	}
	headLen := maxBytes * 2 / 3
	tailLen := maxBytes / 3
	head := trimUTF8Prefix(s, headLen)
	tail := trimUTF8Suffix(s, tailLen)
	msg := fmt.Sprintf("\n\n... [truncated %d bytes] ...\n\n", len(s)-maxBytes)
	return head + msg + tail, true
}

type processListInput struct {
	Filter string `json:"filter,omitempty" jsonschema:"Optional case-insensitive substring filter on process name"`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum number of processes to return (default 50, max 200)"`
}

type processListOutput struct {
	Total     int                    `json:"total"`
	Processes []platform.ProcessInfo `json:"processes"`
}

func registerProcessList(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "process_list",
		Title:       "List Running Processes",
		Description: "List running processes on the host computer sorted by memory usage, optionally filtered by name.",
		Annotations: &mcp.ToolAnnotations{
			Title:         "List Running Processes",
			ReadOnlyHint:  true,
			OpenWorldHint: tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in processListInput) (processListOutput, error) {
		procs, err := deps.Platform.ListProcesses(ctx, in.Filter)
		if err != nil {
			return processListOutput{}, err
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		total := len(procs)
		if len(procs) > limit {
			procs = procs[:limit]
		}
		return processListOutput{Total: total, Processes: procs}, nil
	})
}

type processKillInput struct {
	PID   uint32 `json:"pid" jsonschema:"Process ID (PID) to terminate"`
	Force bool   `json:"force,omitempty" jsonschema:"Force terminate the process"`
}

type processKillOutput struct {
	KilledPID uint32 `json:"killed_pid"`
	Status    string `json:"status"`
}

func registerProcessKill(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "process_kill",
		Title:       "Kill Process",
		Description: "Terminate a running process by PID.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Kill Process",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in processKillInput) (processKillOutput, error) {
		if in.PID == 0 {
			return processKillOutput{}, errors.New("pid must be > 0")
		}
		if in.PID == uint32(os.Getpid()) {
			return processKillOutput{}, errors.New("refusing to terminate the harmony-mcp process itself")
		}
		if err := deps.Platform.KillProcess(ctx, in.PID, in.Force); err != nil {
			return processKillOutput{}, err
		}
		return processKillOutput{KilledPID: in.PID, Status: "terminated"}, nil
	})
}
