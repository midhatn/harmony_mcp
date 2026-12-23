package shell

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/pkg/tools"
)

type interactiveSession struct {
	id        string
	shellName string
	cmd       *exec.Cmd
	pg        *processGroup
	stdin     io.WriteCloser
	doneCh    chan struct{}

	stdinMu     sync.Mutex
	stdinClosed bool
	pendingLine string

	mu       sync.Mutex
	buf      bytes.Buffer
	exited   bool
	exitedAt time.Time
	exitErr  error
}

func (s *interactiveSession) pump(r io.Reader) {
	tmp := make([]byte, 4096)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			s.mu.Lock()
			// Cap internal buffer at 512KB so a noisy process cannot OOM the daemon.
			if s.buf.Len() > 512*1024 {
				s.buf.Reset()
				s.buf.WriteString("...[older output dropped]...\n")
			}
			s.buf.Write(tmp[:n])
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (s *interactiveSession) drain() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.buf.String()
	s.buf.Reset()
	return out, !s.exited
}

func (s *interactiveSession) hasOutput() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Len() > 0
}

func (s *interactiveSession) isExited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited
}

func (s *interactiveSession) close() error {
	s.stdinMu.Lock()
	if !s.stdinClosed && s.stdin != nil {
		s.stdinClosed = true
		_ = s.stdin.Close()
	}
	s.stdinMu.Unlock()
	if s.pg != nil {
		s.pg.Kill()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	return nil
}

const (
	maxConcurrentSessions = 10
	maxRetainedExited     = 16
	exitedSessionGrace    = 60 * time.Second
)

type sessionManager struct {
	mu            sync.Mutex
	pendingStarts int
	sessions      map[string]*interactiveSession
}

func newSessionManager() *sessionManager {
	return &sessionManager{sessions: make(map[string]*interactiveSession)}
}

func (m *sessionManager) pruneExitedLocked(now time.Time) {
	type exitedItem struct {
		id string
		at time.Time
	}
	var exited []exitedItem
	for id, s := range m.sessions {
		s.mu.Lock()
		isEx := s.exited
		at := s.exitedAt
		s.mu.Unlock()
		if !isEx {
			continue
		}
		if !at.IsZero() && now.Sub(at) > exitedSessionGrace {
			delete(m.sessions, id)
			continue
		}
		exited = append(exited, exitedItem{id: id, at: at})
	}
	for len(exited) > maxRetainedExited {
		oldestIdx := 0
		for i := 1; i < len(exited); i++ {
			if exited[i].at.Before(exited[oldestIdx].at) {
				oldestIdx = i
			}
		}
		delete(m.sessions, exited[oldestIdx].id)
		exited = append(exited[:oldestIdx], exited[oldestIdx+1:]...)
	}
}

func (m *sessionManager) activeCountLocked() int {
	n := m.pendingStarts
	for _, s := range m.sessions {
		if !s.isExited() {
			n++
		}
	}
	return n
}

func (m *sessionManager) Close() {
	m.mu.Lock()
	list := make([]*interactiveSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		list = append(list, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range list {
		_ = s.close()
	}
}

func registerInteractiveSessions(srv *mcp.Server, deps tools.Dependencies) {
	mgr := newSessionManager()
	if deps.Tracker != nil {
		deps.Tracker.RegisterCleanup(mgr.Close)
	}
	registerSessionStart(srv, deps, mgr)
	registerSessionSend(srv, deps, mgr)
	registerSessionClose(srv, deps, mgr)
}

type sessionStartInput struct {
	Shell string `json:"shell,omitempty" jsonschema:"Shell to spawn: powershell (default on Windows), pwsh, cmd, or sh"`
	Cwd   string `json:"cwd,omitempty" jsonschema:"Optional starting working directory"`
}

type sessionStartOutput struct {
	SessionID string `json:"session_id"`
	Shell     string `json:"shell"`
	Status    string `json:"status"`
}

func registerSessionStart(srv *mcp.Server, deps tools.Dependencies, mgr *sessionManager) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "shell_session_start",
		Title:       "Start Interactive Shell Session",
		Description: "Start a persistent interactive shell session that preserves working directory, environment variables, virtualenvs, and long-running background processes across multiple commands.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Start Interactive Shell Session",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(true),
		},
	}, func(_ context.Context, in sessionStartInput) (sessionStartOutput, error) {
		if in.Cwd != "" {
			if err := deps.Policy.CheckPath(in.Cwd, false); err != nil {
				return sessionStartOutput{}, err
			}
		}

		mgr.mu.Lock()
		mgr.pruneExitedLocked(time.Now())
		if mgr.activeCountLocked() >= maxConcurrentSessions {
			mgr.mu.Unlock()
			return sessionStartOutput{}, errors.New("maximum 10 concurrent interactive shell sessions reached; close an existing session first")
		}
		mgr.pendingStarts++
		mgr.mu.Unlock()

		committed := false
		defer func() {
			if !committed {
				mgr.mu.Lock()
				mgr.pendingStarts--
				mgr.mu.Unlock()
			}
		}()

		bin, args := resolveInteractiveShell(in.Shell)
		cmd := exec.Command(bin, args...)
		configureProcessGroup(cmd)
		if in.Cwd != "" {
			cmd.Dir = in.Cwd
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return sessionStartOutput{}, err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return sessionStartOutput{}, err
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			return sessionStartOutput{}, err
		}
		if err := cmd.Start(); err != nil {
			return sessionStartOutput{}, fmt.Errorf("start shell %q: %w", bin, err)
		}
		pg := attachProcessGroup(cmd)

		var idBytes [6]byte
		_, _ = rand.Read(idBytes[:])
		id := "sh_" + hex.EncodeToString(idBytes[:])

		sess := &interactiveSession{
			id:        id,
			shellName: bin,
			cmd:       cmd,
			pg:        pg,
			stdin:     stdin,
			doneCh:    make(chan struct{}),
		}
		var pumps sync.WaitGroup
		pumps.Add(2)
		go func() {
			defer pumps.Done()
			sess.pump(stdout)
		}()
		go func() {
			defer pumps.Done()
			sess.pump(stderr)
		}()
		go func() {
			// Let both output readers reach EOF before cmd.Wait closes the pipes,
			// so final output is never lost and no send sees partial output.
			pumps.Wait()
			err := cmd.Wait()
			if sess.pg != nil {
				sess.pg.Close()
			}
			sess.mu.Lock()
			sess.exited = true
			sess.exitedAt = time.Now()
			sess.exitErr = err
			sess.mu.Unlock()
			close(sess.doneCh)
		}()

		mgr.mu.Lock()
		mgr.pendingStarts--
		mgr.sessions[id] = sess
		committed = true
		mgr.mu.Unlock()

		return sessionStartOutput{SessionID: id, Shell: bin, Status: "started"}, nil
	})
}

type sessionSendInput struct {
	SessionID     string `json:"session_id" jsonschema:"Interactive session ID from shell_session_start"`
	Input         string `json:"input,omitempty" jsonschema:"Command or text to write to session stdin (leave empty to just read new output)"`
	AppendNewline *bool  `json:"append_newline,omitempty" jsonschema:"Append newline after input (default true)"`
	WaitMs        int    `json:"wait_ms,omitempty" jsonschema:"Milliseconds to wait for command output (default 1500, max 30000)"`
}

type sessionSendOutput struct {
	SessionID string `json:"session_id"`
	Output    string `json:"output"`
	Running   bool   `json:"running"`
	Truncated bool   `json:"truncated,omitempty"`
}

func registerSessionSend(srv *mcp.Server, deps tools.Dependencies, mgr *sessionManager) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "shell_session_send",
		Title:       "Send Input to Shell Session",
		Description: "Send a command or stdin text to an active interactive shell session and read buffered output.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Send Input to Shell Session",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(true),
		},
	}, func(ctx context.Context, in sessionSendInput) (sessionSendOutput, error) {
		mgr.mu.Lock()
		sess, ok := mgr.sessions[in.SessionID]
		mgr.mu.Unlock()
		if !ok {
			return sessionSendOutput{}, fmt.Errorf("unknown session_id %q", in.SessionID)
		}

		if in.Input != "" {
			payload := in.Input
			appendNL := true
			if in.AppendNewline != nil {
				appendNL = *in.AppendNewline
			}

			sess.stdinMu.Lock()
			if sess.stdinClosed {
				sess.stdinMu.Unlock()
				return sessionSendOutput{}, errors.New("session stdin is closed")
			}

			// Reassemble split chunks across append_newline=false calls before running
			// Policy.CheckCommand so blocked commands cannot be smuggled across writes.
			assembled := sess.pendingLine + payload
			if err := deps.Policy.CheckCommand(assembled); err != nil {
				sess.stdinMu.Unlock()
				return sessionSendOutput{}, err
			}
			for _, line := range strings.Split(strings.ReplaceAll(assembled, "\r\n", "\n"), "\n") {
				if strings.TrimSpace(line) != "" {
					if err := deps.Policy.CheckCommand(line); err != nil {
						sess.stdinMu.Unlock()
						return sessionSendOutput{}, err
					}
				}
			}

			writePayload := payload
			if appendNL && !strings.HasSuffix(writePayload, "\n") {
				if runtime.GOOS == "windows" {
					writePayload += "\r\n"
				} else {
					writePayload += "\n"
				}
			}
			_, writeErr := io.WriteString(sess.stdin, writePayload)
			if writeErr == nil {
				if appendNL || strings.HasSuffix(payload, "\n") || strings.HasSuffix(payload, "\r") {
					sess.pendingLine = ""
				} else {
					norm := strings.ReplaceAll(assembled, "\r\n", "\n")
					if idx := strings.LastIndexAny(norm, "\n\r"); idx >= 0 {
						sess.pendingLine = norm[idx+1:]
					} else {
						sess.pendingLine = norm
					}
					if len(sess.pendingLine) > 4096 {
						sess.pendingLine = trimUTF8Suffix(sess.pendingLine, 4096)
					}
				}
			}
			sess.stdinMu.Unlock()
			if writeErr != nil {
				return sessionSendOutput{}, fmt.Errorf("write to session stdin: %w", writeErr)
			}
		}

		waitMs := in.WaitMs
		if waitMs <= 0 {
			waitMs = 1500
		}
		if waitMs > 30000 {
			waitMs = 30000
		}

		// A read-only poll returns already-buffered output immediately instead of waiting.
		if in.Input != "" || !sess.hasOutput() {
			// Wait the requested wait_ms, or return early if the session process exits
			// (in which case no more output can arrive).
			deadline := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
			defer deadline.Stop()
			select {
			case <-deadline.C:
			case <-sess.doneCh:
			case <-ctx.Done():
				return sessionSendOutput{}, ctx.Err()
			}
		}

		raw, running := sess.drain()
		maxBytes := deps.Policy.Config().MaxOutputBytes
		trimmed, truncated := truncateInlineOutput(raw, maxBytes)
		return sessionSendOutput{
			SessionID: in.SessionID,
			Output:    trimmed,
			Running:   running,
			Truncated: truncated,
		}, nil
	})
}

type sessionCloseInput struct {
	SessionID string `json:"session_id" jsonschema:"Interactive session ID to close"`
}

type sessionCloseOutput struct {
	SessionID string `json:"session_id"`
	Status    string `json:"status"`
}

func registerSessionClose(srv *mcp.Server, deps tools.Dependencies, mgr *sessionManager) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "shell_session_close",
		Title:       "Close Shell Session",
		Description: "Terminate and clean up an interactive shell session.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Close Shell Session",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in sessionCloseInput) (sessionCloseOutput, error) {
		mgr.mu.Lock()
		sess, ok := mgr.sessions[in.SessionID]
		if ok {
			delete(mgr.sessions, in.SessionID)
		}
		mgr.mu.Unlock()
		if !ok {
			return sessionCloseOutput{}, fmt.Errorf("unknown session_id %q", in.SessionID)
		}
		_ = sess.close()
		return sessionCloseOutput{SessionID: in.SessionID, Status: "closed"}, nil
	})
}

func resolveInteractiveShell(requested string) (string, []string) {
	req := strings.ToLower(strings.TrimSpace(requested))
	if runtime.GOOS == "windows" {
		switch req {
		case "cmd", "cmd.exe":
			return "cmd.exe", []string{"/Q"}
		case "pwsh":
			if p := lookPwsh(); p != "" {
				return p, []string{"-NoLogo", "-NoProfile", "-Command", "-"}
			}
			return "powershell.exe", []string{"-NoLogo", "-NoProfile", "-Command", "-"}
		default:
			if p := lookPwsh(); p != "" && req == "" {
				return p, []string{"-NoLogo", "-NoProfile", "-Command", "-"}
			}
			return "powershell.exe", []string{"-NoLogo", "-NoProfile", "-Command", "-"}
		}
	}
	switch req {
	case "bash":
		return "bash", nil
	case "zsh":
		return "zsh", nil
	default:
		return "sh", nil
	}
}
