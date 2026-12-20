package shell

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// Register adds shell, interactive session, and process management tools to the MCP server.
func Register(srv *mcp.Server, deps tools.Dependencies) {
	registerShellExec(srv, deps)
	registerInteractiveSessions(srv, deps)
	registerProcessList(srv, deps)
	registerProcessKill(srv, deps)
}

type shellExecInput struct {
	Command    string            `json:"command" jsonschema:"The shell command to execute on the host computer"`
	Shell      string            `json:"shell,omitempty" jsonschema:"Optional shell to use: powershell (default on Windows), pwsh, cmd, or sh"`
	Cwd        string            `json:"cwd,omitempty" jsonschema:"Optional working directory for the command"`
	TimeoutSec int               `json:"timeout_sec,omitempty" jsonschema:"Optional execution timeout in seconds (default from config, max 600)"`
	Env        map[string]string `json:"env,omitempty" jsonschema:"Optional extra environment variables to inject"`
}

type shellExecOutput struct {
	ExitCode      int    `json:"exit_code"`
	Stdout        string `json:"stdout"`
	Stderr        string `json:"stderr"`
	TimedOut      bool   `json:"timed_out"`
	Truncated     bool   `json:"truncated,omitempty"`
	FullOutputLog string `json:"full_output_log,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
}

func registerShellExec(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "shell_exec",
		Title:       "Execute Shell Command",
		Description: "Execute a command in PowerShell, cmd, or sh on the host computer and return stdout, stderr, and exit code. Emits live progress notifications during long runs and cleans up entire child process trees on cancellation.",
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

		doneCh := make(chan struct{})
		go func() {
			select {
			case <-execCtx.Done():
				pg.Kill()
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
			case <-doneCh:
			}
		}()

		var stdoutBuf, stderrBuf bytes.Buffer
		var tailMu sync.Mutex
		var lastLine string
		var lineCount int

		tools.ReportProgress(ctx, 0, 0, "Started: "+summarizeCommand(in.Command))

		pump := func(r io.Reader, dst *bytes.Buffer) {
			br := bufio.NewReaderSize(r, 8192)
			for {
				chunk, readErr := br.ReadString('\n')
				if len(chunk) > 0 {
					dst.WriteString(chunk)
					clean := cleanProgressLine(chunk)
					if clean != "" {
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
			pump(stdoutPipe, &stdoutBuf)
		}()
		go func() {
			defer pumpWG.Done()
			pump(stderrPipe, &stderrBuf)
		}()

		// Periodic live progress reporter over MCP notifications/progress.
		progressDone := make(chan struct{})
		go func() {
			ticker := time.NewTicker(1200 * time.Millisecond)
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
		close(progressDone)
		close(doneCh)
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
		} else if errors.Is(execCtx.Err(), context.Canceled) {
			return out, context.Canceled
		} else if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				out.ExitCode = exitErr.ExitCode()
			} else {
				return out, fmt.Errorf("shell %q failed: %w", bin, waitErr)
			}
		}

		maxBytes := deps.Policy.Config().MaxOutputBytes
		stdoutStr, trunc1, log1 := truncateOutput(stdoutBuf.String(), maxBytes, "stdout")
		stderrStr, trunc2, log2 := truncateOutput(stderrBuf.String(), maxBytes/2, "stderr")
		out.Stdout = stdoutStr
		out.Stderr = stderrStr
		out.Truncated = trunc1 || trunc2
		if log1 != "" {
			out.FullOutputLog = log1
		} else if log2 != "" {
			out.FullOutputLog = log2
		}

		return out, nil
	})
}

func summarizeCommand(cmd string) string {
	s := strings.Join(strings.Fields(cmd), " ")
	if len(s) > 80 {
		return s[:77] + "..."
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
		s = s[:157] + "..."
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
	tmpPath := filepath.Join(os.TempDir(), fmt.Sprintf("harmony-mcp-%s-%d.log", label, time.Now().UnixNano()))
	if err := os.WriteFile(tmpPath, []byte(s), 0o600); err == nil {
		spillPath = tmpPath
	}
	headLen := maxBytes * 2 / 3
	tailLen := maxBytes / 3
	msg := fmt.Sprintf("\n\n... [truncated %d bytes; full output saved to %s] ...\n\n", len(s)-maxBytes, spillPath)
	return s[:headLen] + msg + s[len(s)-tailLen:], true, spillPath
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
		if err := deps.Platform.KillProcess(ctx, in.PID, in.Force); err != nil {
			return processKillOutput{}, err
		}
		return processKillOutput{KilledPID: in.PID, Status: "terminated"}, nil
	})
}
