// SPDX-License-Identifier: MIT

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

const (
	maxSessionHistoryBytes = 512 * 1024 // 512 KiB retained ring buffer per session
	defaultSessionWaitMs   = 1500
	maxSessionWaitMs       = 30000
)

type interactiveSession struct {
	id         string
	shellName  string
	cmd        *exec.Cmd
	pg         *processGroup
	stdin      io.WriteCloser
	doneCh     chan struct{}
	cancelExec context.CancelFunc

	stdinMu     sync.Mutex
	stdinClosed bool
	pendingLine string

	mu            sync.Mutex
	history       []byte // retained output tail starting at baseOffset
	baseOffset    int64  // monotonic byte offset of history[0]
	totalBytes    int64  // monotonic byte offset at end of history (= baseOffset + len(history))
	readCursor    int64  // implicit cursor for legacy polls that omit cursor
	lastLine      string
	promoted      bool
	initStdout    bytes.Buffer
	initStderr    bytes.Buffer
	initTruncated bool
	exited        bool
	exitedAt      time.Time
	exitErr       error
	exitCode      int
	hasExit       bool
}

func newSessionID() string {
	var idBytes [6]byte
	_, _ = rand.Read(idBytes[:])
	return "sh_" + hex.EncodeToString(idBytes[:])
}

func (s *interactiveSession) appendOutput(chunk []byte, stream string) {
	if len(chunk) == 0 {
		return
	}
	line := latestCleanLine(chunk)

	s.mu.Lock()
	if !s.promoted {
		switch stream {
		case "stdout":
			if s.initStdout.Len() < maxSessionHistoryBytes {
				take := min(len(chunk), maxSessionHistoryBytes-s.initStdout.Len())
				_, _ = s.initStdout.Write(chunk[:take])
				if take < len(chunk) {
					s.initTruncated = true
				}
			} else {
				s.initTruncated = true
			}
		case "stderr":
			if s.initStderr.Len() < maxSessionHistoryBytes {
				take := min(len(chunk), maxSessionHistoryBytes-s.initStderr.Len())
				_, _ = s.initStderr.Write(chunk[:take])
				if take < len(chunk) {
					s.initTruncated = true
				}
			} else {
				s.initTruncated = true
			}
		}
	}

	s.history = append(s.history, chunk...)
	s.totalBytes += int64(len(chunk))
	if len(s.history) > maxSessionHistoryBytes {
		drop := len(s.history) - maxSessionHistoryBytes
		s.baseOffset += int64(drop)
		trimmed := make([]byte, maxSessionHistoryBytes)
		copy(trimmed, s.history[drop:])
		s.history = trimmed
	}
	if line != "" {
		s.lastLine = line
	}
	s.mu.Unlock()
}

func latestCleanLine(chunk []byte) string {
	lines := strings.Split(string(chunk), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if c := cleanProgressLine(lines[i]); c != "" {
			return c
		}
	}
	return ""
}

func (s *interactiveSession) pump(r io.Reader) {
	s.pumpStream(r, "")
}

func (s *interactiveSession) pumpStream(r io.Reader, stream string) {
	tmp := make([]byte, 4096)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			s.appendOutput(tmp[:n], stream)
		}
		if err != nil {
			return
		}
	}
}

type sessionReadResult struct {
	output     string
	nextCursor int64
	running    bool
	exitCode   *int
	cursorGap  bool
	truncated  bool
	hasMore    bool
}

func (s *interactiveSession) readOutput(cursor *int64, maxBytes int) sessionReadResult {
	s.mu.Lock()
	defer s.mu.Unlock()

	var start int64
	explicitCursor := cursor != nil
	if explicitCursor {
		start = *cursor
		if start < 0 {
			start = 0
		}
	} else {
		start = s.readCursor
	}

	cursorGap := false
	if start < s.baseOffset {
		cursorGap = true
		start = s.baseOffset
	}
	if start > s.totalBytes {
		start = s.totalBytes
	}

	rel := int(start - s.baseOffset)
	rawBytes := s.history[rel:]

	var res sessionReadResult
	res.running = !s.exited
	res.cursorGap = cursorGap
	if s.exited && s.hasExit {
		ec := s.exitCode
		res.exitCode = &ec
	}

	if explicitCursor {
		if maxBytes > 0 && len(rawBytes) > maxBytes {
			chunkStr := trimUTF8Prefix(string(rawBytes), maxBytes)
			if len(chunkStr) == 0 && len(rawBytes) > 0 {
				chunkStr = string(rawBytes[:1])
			}
			res.output = chunkStr
			res.nextCursor = start + int64(len(chunkStr))
			res.hasMore = res.nextCursor < s.totalBytes
			res.truncated = res.hasMore
		} else {
			res.output = string(rawBytes)
			res.nextCursor = s.totalBytes
		}
		if res.nextCursor > s.readCursor {
			s.readCursor = res.nextCursor
		}
		return res
	}

	// Implicit-cursor mode (legacy callers omitting cursor): advance to end and apply inline truncation.
	s.readCursor = s.totalBytes
	res.nextCursor = s.totalBytes
	res.output, res.truncated = truncateInlineOutput(string(rawBytes), maxBytes)
	return res
}

func (s *interactiveSession) hasUnread(cursor *int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := s.readCursor
	if cursor != nil {
		start = *cursor
		if start < 0 {
			start = 0
		}
	}
	if start < s.baseOffset {
		start = s.baseOffset
	}
	return s.totalBytes > start
}

func (s *interactiveSession) progressSnapshot() (lastLine string, totalBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastLine, s.totalBytes
}

func (s *interactiveSession) markExited(err error, timedOut bool) {
	exitCode := 0
	if timedOut {
		exitCode = -1
	} else if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	s.mu.Lock()
	s.exited = true
	s.exitedAt = time.Now()
	s.exitErr = err
	s.exitCode = exitCode
	s.hasExit = true
	s.mu.Unlock()
}

func (s *interactiveSession) isExited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited
}

func (s *interactiveSession) close() error {
	if s.cancelExec != nil {
		s.cancelExec()
	}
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

// closeAndReap terminates the session process group and waits boundedly for cmd.Wait
// to reap the child process so closed or cancelled sessions never leave zombies behind.
func (s *interactiveSession) closeAndReap(timeout time.Duration) error {
	_ = s.close()
	if s.doneCh == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-s.doneCh:
	case <-timer.C:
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

func (m *sessionManager) registerExisting(sess *interactiveSession) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneExitedLocked(time.Now())
	if m.activeCountLocked() >= maxConcurrentSessions {
		return errors.New("maximum 10 concurrent interactive shell sessions reached; close an existing session first")
	}
	m.sessions[sess.id] = sess
	return nil
}

func (m *sessionManager) remove(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

func (m *sessionManager) Close() {
	m.mu.Lock()
	list := make([]*interactiveSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		list = append(list, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range list {
		wg.Add(1)
		go func(sess *interactiveSession) {
			defer wg.Done()
			_ = sess.closeAndReap(2 * time.Second)
		}(s)
	}
	wg.Wait()
}

func registerInteractiveSessions(srv *mcp.Server, deps tools.Dependencies, mgr *sessionManager) {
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
	Cursor    int64  `json:"cursor"`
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

		id := newSessionID()
		sess := &interactiveSession{
			id:        id,
			shellName: bin,
			cmd:       cmd,
			pg:        pg,
			stdin:     stdin,
			doneCh:    make(chan struct{}),
			promoted:  true,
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
			sess.markExited(err, false)
			close(sess.doneCh)
		}()

		mgr.mu.Lock()
		mgr.pendingStarts--
		mgr.sessions[id] = sess
		committed = true
		mgr.mu.Unlock()

		return sessionStartOutput{SessionID: id, Shell: bin, Status: "started", Cursor: 0}, nil
	})
}

type sessionSendInput struct {
	SessionID     string `json:"session_id" jsonschema:"Interactive session ID from shell_session_start or a still_running shell_exec"`
	Input         string `json:"input,omitempty" jsonschema:"Command or text to write to session stdin (leave empty to poll new output)"`
	AppendNewline *bool  `json:"append_newline,omitempty" jsonschema:"Append newline after input (default true)"`
	WaitMs        int    `json:"wait_ms,omitempty" jsonschema:"Milliseconds to wait for command output (default 1500, max 30000)"`
	Cursor        *int64 `json:"cursor,omitempty" jsonschema:"Optional monotonic byte offset returned by a previous still_running response to resume lossless output polling"`
}

type sessionSendOutput struct {
	SessionID    string `json:"session_id"`
	Output       string `json:"output"`
	Running      bool   `json:"running"`
	StillRunning bool   `json:"still_running"`
	Status       string `json:"status"`
	Cursor       int64  `json:"cursor"`
	CursorGap    bool   `json:"cursor_gap,omitempty"`
	HasMore      bool   `json:"has_more,omitempty"`
	ExitCode     *int   `json:"exit_code,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
	DurationMs   int64  `json:"duration_ms"`
}

func registerSessionSend(srv *mcp.Server, deps tools.Dependencies, mgr *sessionManager) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "shell_session_send",
		Title:       "Send Input or Poll Shell Session",
		Description: "Send a command or stdin text to an active interactive shell session (or poll incremental output with cursor) and stream periodic notifications/progress heartbeats while waiting. Returns still_running=true with a continuation cursor when the process remains active after wait_ms.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Send Input or Poll Shell Session",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(true),
		},
	}, func(ctx context.Context, in sessionSendInput) (sessionSendOutput, error) {
		if in.Cursor != nil && *in.Cursor < 0 {
			return sessionSendOutput{}, errors.New("cursor must be >= 0")
		}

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
			if sess.stdinClosed || sess.stdin == nil {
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
			waitMs = defaultSessionWaitMs
		}
		if waitMs > maxSessionWaitMs {
			waitMs = maxSessionWaitMs
		}

		waitStart := time.Now()
		hbInterval := tools.EffectiveProgressHeartbeatInterval(deps.ProgressHeartbeatInterval)

		// A read-only poll returns already-buffered unread output immediately instead of waiting.
		if in.Input != "" || !sess.hasUnread(in.Cursor) {
			deadline := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
			defer deadline.Stop()

			heartbeat := time.NewTicker(hbInterval)
			defer heartbeat.Stop()

			hbStep := 1.0
			waiting := true
			for waiting {
				select {
				case <-deadline.C:
					waiting = false
				case <-sess.doneCh:
					waiting = false
				case <-ctx.Done():
					return sessionSendOutput{}, ctx.Err()
				case <-heartbeat.C:
					line, totalBytes := sess.progressSnapshot()
					msg := line
					if msg == "" {
						msg = fmt.Sprintf("Still running session %s (%s, %d bytes)...",
							in.SessionID, time.Since(waitStart).Round(time.Millisecond), totalBytes)
					}
					tools.ReportProgress(ctx, hbStep, 0, msg)
					hbStep++
				}
			}
		}

		maxBytes := deps.Policy.Config().MaxOutputBytes
		rd := sess.readOutput(in.Cursor, maxBytes)
		status := "exited"
		if rd.running {
			status = "still_running"
		}
		return sessionSendOutput{
			SessionID:    in.SessionID,
			Output:       rd.output,
			Running:      rd.running,
			StillRunning: rd.running,
			Status:       status,
			Cursor:       rd.nextCursor,
			CursorGap:    rd.cursorGap,
			HasMore:      rd.hasMore,
			ExitCode:     rd.exitCode,
			Truncated:    rd.truncated,
			DurationMs:   time.Since(waitStart).Milliseconds(),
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
		_ = sess.closeAndReap(2 * time.Second)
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
