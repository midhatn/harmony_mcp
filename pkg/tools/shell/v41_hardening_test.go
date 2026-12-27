// SPDX-License-Identifier: MIT

package shell

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func TestShellExecNewlineFreeLargeOutputAndCarriageReturnProgress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh test runs on Unix/CI")
	}
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	cfg.Policy.MaxOutputBytes = 512
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	tracker := tools.NewExecutionTracker()
	defer tracker.Close()

	var progMu sync.Mutex
	var progMsgs []string

	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-v41-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:                    pol,
		Transport:                 "http",
		Tracker:                   tracker,
		Registry:                  tools.NewRegistry(),
		ProgressHeartbeatInterval: 40 * time.Millisecond,
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "shell-v41-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			progMu.Lock()
			progMsgs = append(progMsgs, req.Params.Message)
			progMu.Unlock()
		},
	})
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// 1. Huge single-line output without any '\n' must stay bounded, valid UTF-8, and spill to disk.
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_exec",
		Arguments: map[string]any{
			"shell":       "sh",
			"command":     `python3 -c "import sys; sys.stdout.write('مرحبا_' * 25000); sys.stdout.flush()"`,
			"timeout_sec": 15,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("shell_exec large newline-free failed: err=%v res=%+v", err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var out shellExecOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal shellExecOutput: %v", err)
	}
	if !out.Truncated || out.FullOutputLog == "" {
		t.Fatalf("expected truncated=true and non-empty spill log, got %+v", out)
	}
	if !utf8.ValidString(out.Stdout) {
		t.Fatalf("truncated Arabic stdout is invalid UTF-8")
	}
	if info, statErr := os.Stat(out.FullOutputLog); statErr != nil || info.Size() < 100000 {
		t.Fatalf("expected full spill log on disk, statErr=%v info=%v", statErr, info)
	}

	// 2. '\r'-only progress bar updates must surface in notifications/progress heartbeats.
	progMu.Lock()
	progMsgs = nil
	progMu.Unlock()
	res2, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_exec",
		Arguments: map[string]any{
			"shell":       "sh",
			"command":     `printf "step 1\rstep 2\rprogress 75%%"; sleep 0.18; printf "\rdone\n"`,
			"timeout_sec": 10,
		},
		Meta: mcp.Meta{"progressToken": "tok-cr-progress"},
	})
	if err != nil || res2.IsError {
		t.Fatalf("shell_exec CR progress failed: err=%v res=%+v", err, res2)
	}
	progMu.Lock()
	joined := strings.Join(progMsgs, " | ")
	progMu.Unlock()
	if !strings.Contains(joined, "progress 75%") && !strings.Contains(joined, "done") {
		t.Fatalf("expected CR progress heartbeat message, got %q", joined)
	}
}

func TestShellSessionCloseReapsChildDeterministically(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh reap test runs on Unix/CI")
	}
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	mgr := newSessionManager()
	defer mgr.Close()

	tracker := tools.NewExecutionTracker()
	defer tracker.Close()

	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-reap-test", Version: "1.0.0"}, nil)
	deps := tools.Dependencies{
		Policy:    pol,
		Transport: "http",
		Tracker:   tracker,
		Registry:  tools.NewRegistry(),
	}
	registerShellExec(srv, deps, mgr)
	registerInteractiveSessions(srv, deps, mgr)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "shell-reap-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// Promote a long-running shell_exec via wait_ms into a still_running session.
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_exec",
		Arguments: map[string]any{
			"shell":       "sh",
			"command":     "echo boot_ok; sleep 30",
			"wait_ms":     250,
			"timeout_sec": 30,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("shell_exec wait_ms failed: err=%v res=%+v", err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var execOut shellExecOutput
	if err := json.Unmarshal(raw, &execOut); err != nil {
		t.Fatalf("unmarshal execOut: %v", err)
	}
	if !execOut.StillRunning || execOut.SessionID == "" {
		t.Fatalf("expected still_running with session_id, got %+v", execOut)
	}

	mgr.mu.Lock()
	internalSess := mgr.sessions[execOut.SessionID]
	mgr.mu.Unlock()
	if internalSess == nil {
		t.Fatalf("expected session %q in manager", execOut.SessionID)
	}

	// Closing via shell_session_close must synchronously reap child (doneCh already closed).
	closeRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_close",
		Arguments: map[string]any{"session_id": execOut.SessionID},
	})
	if err != nil || closeRes.IsError {
		t.Fatalf("shell_session_close failed: err=%v res=%+v", err, closeRes)
	}
	select {
	case <-internalSess.doneCh:
		// Reaped before shell_session_close returned!
	default:
		t.Fatalf("child process was not reaped before shell_session_close returned")
	}
}
