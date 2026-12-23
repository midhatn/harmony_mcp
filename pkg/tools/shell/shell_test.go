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

func TestShellExecCancellationKillsProcessTreeQuickly(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	tracker := tools.NewExecutionTracker()
	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:    pol,
		Transport: "http",
		Tracker:   tracker,
		Registry:  tools.NewRegistry(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "shell-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// Spawn a long-sleeping nested command and cancel via tracker.CancelAll() after 350ms.
	cmdStr := "sleep 30"
	shName := "sh"
	if runtime.GOOS == "windows" {
		shName = "cmd"
		cmdStr = "cmd /c ping -n 30 127.0.0.1 >nul"
	}

	go func() {
		time.Sleep(350 * time.Millisecond)
		tracker.CancelAll()
	}()

	start := time.Now()
	res, callErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_exec",
		Arguments: map[string]any{"shell": shName, "command": cmdStr, "timeout_sec": 30},
	})
	elapsed := time.Since(start)
	if callErr == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected cancelled shell_exec to return error, got res=%+v", res)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("cancelled shell_exec took too long to terminate process tree: %v", elapsed)
	}
}

func TestShellSecurityEnvSplitSessionSelfKillAndBoundedOutput(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.Profile = config.ProfileBalanced
	cfg.Policy.AuditLogPath = ""
	cfg.Policy.MaxOutputBytes = 256
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	tracker := tools.NewExecutionTracker()
	defer tracker.Close()

	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-sec-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:    pol,
		Transport: "http",
		Tracker:   tracker,
		Registry:  tools.NewRegistry(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "shell-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// 1. Dangerous env var injection in shell_exec must be rejected.
	envRes, envErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_exec",
		Arguments: map[string]any{
			"command": "echo hi",
			"env":     map[string]string{"LD_PRELOAD": "/tmp/pwn.so"},
		},
	})
	if envErr == nil && (envRes == nil || !envRes.IsError) {
		t.Fatalf("expected LD_PRELOAD env injection rejected")
	}

	// 2. process_kill refuses self-termination.
	killRes, killErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "process_kill",
		Arguments: map[string]any{"pid": uint32(os.Getpid())},
	})
	if killErr == nil && (killRes == nil || !killRes.IsError) {
		t.Fatalf("expected process_kill(self PID) rejected")
	}

	// 3. shell_session_send blocks split-stdin chunking bypass of balancedDeny.
	shName := "sh"
	if runtime.GOOS == "windows" {
		shName = "cmd"
	}
	startRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_start",
		Arguments: map[string]any{"shell": shName},
	})
	if err != nil || startRes.IsError {
		t.Fatalf("shell_session_start: err=%v res=%+v", err, startRes)
	}
	var started struct {
		SessionID string `json:"session_id"`
	}
	bStart, _ := json.Marshal(startRes.StructuredContent)
	_ = json.Unmarshal(bStart, &started)

	// Chunk 1: "disk" with append_newline=false
	c1, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_session_send",
		Arguments: map[string]any{
			"session_id":     started.SessionID,
			"input":          "disk",
			"append_newline": false,
			"wait_ms":        50,
		},
	})
	if err != nil || c1.IsError {
		t.Fatalf("chunk 1 failed unexpectedly: err=%v res=%+v", err, c1)
	}
	// Chunk 2: "part" completes "diskpart" -> must be BLOCKED!
	c2, c2Err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_session_send",
		Arguments: map[string]any{
			"session_id":     started.SessionID,
			"input":          "part",
			"append_newline": true,
			"wait_ms":        50,
		},
	})
	if c2Err == nil && (c2 == nil || !c2.IsError) {
		t.Fatalf("expected split-chunk 'disk'+'part' to be blocked by balancedDeny")
	}

	// Concurrent sends + close must be race-free under -race.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = sess.CallTool(ctx, &mcp.CallToolParams{
				Name:      "shell_session_send",
				Arguments: map[string]any{"session_id": started.SessionID, "input": "echo ok", "wait_ms": 20},
			})
		}()
	}
	_, _ = sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_close",
		Arguments: map[string]any{"session_id": started.SessionID},
	})
	wg.Wait()

	// 4. Exited sessions must NOT permanently exhaust the 10-session concurrent cap.
	for i := 0; i < 12; i++ {
		sr, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "shell_session_start",
			Arguments: map[string]any{"shell": shName},
		})
		if err != nil || sr.IsError {
			t.Fatalf("sequential session #%d failed (exited sessions exhausted cap): err=%v res=%+v", i+1, err, sr)
		}
		var stOut struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(sr.StructuredContent)
		_ = json.Unmarshal(raw, &stOut)
		_, _ = sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "shell_session_send",
			Arguments: map[string]any{"session_id": stOut.SessionID, "input": "exit", "wait_ms": 2000},
		})
	}
}

func TestBoundedStreamRAMCapAndUTF8Truncation(t *testing.T) {
	defer CleanupSpillFiles()
	bs := newBoundedStream(200, "test")
	chunk := []byte(strings.Repeat("مرحبا_世界_12345\n", 100))
	for i := 0; i < 20; i++ {
		bs.Write(chunk)
	}
	out, trunc, spillPath := bs.Finalize()
	if !trunc || spillPath == "" {
		t.Fatalf("expected truncated output with spill file, trunc=%v spill=%q", trunc, spillPath)
	}
	if !utf8.ValidString(out) {
		t.Fatalf("boundedStream produced invalid UTF-8 output")
	}
	if len(bs.head) > bs.headCap || len(bs.tail) > bs.tailCap {
		t.Fatalf("boundedStream exceeded RAM cap: head=%d/%d tail=%d/%d", len(bs.head), bs.headCap, len(bs.tail), bs.tailCap)
	}
	if _, err := os.Stat(spillPath); err != nil {
		t.Fatalf("spill file missing: %v", err)
	}
	CleanupSpillFiles()
	if _, err := os.Stat(spillPath); !os.IsNotExist(err) {
		t.Fatalf("expected CleanupSpillFiles to delete %s", spillPath)
	}

	if s := summarizeCommand(strings.Repeat("العربية", 40)); !utf8.ValidString(s) {
		t.Fatalf("summarizeCommand produced invalid UTF-8")
	}
	if s := cleanProgressLine(strings.Repeat("日本語", 80)); !utf8.ValidString(s) {
		t.Fatalf("cleanProgressLine produced invalid UTF-8")
	}
}
