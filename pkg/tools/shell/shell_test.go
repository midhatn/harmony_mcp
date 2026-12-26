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

func TestShellSessionStillRunningCursorAndProgressHeartbeat(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	cfg.Policy.MaxOutputBytes = 4096
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	tracker := tools.NewExecutionTracker()
	defer tracker.Close()

	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-hb-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:                    pol,
		Transport:                 "http",
		ProgressHeartbeatInterval: 50 * time.Millisecond,
		Tracker:                   tracker,
		Registry:                  tools.NewRegistry(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}

	var progMu sync.Mutex
	var progressEvents []*mcp.ProgressNotificationParams
	client := mcp.NewClient(&mcp.Implementation{Name: "hb-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			progMu.Lock()
			progressEvents = append(progressEvents, req.Params)
			progMu.Unlock()
		},
	})
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	shName := "sh"
	longCmd := "echo step-one; sleep 0.35; echo step-two"
	if runtime.GOOS == "windows" {
		shName = "cmd"
		longCmd = "echo step-one & ping -n 2 127.0.0.1 >nul & echo step-two"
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
		Cursor    int64  `json:"cursor"`
	}
	rawStart, _ := json.Marshal(startRes.StructuredContent)
	_ = json.Unmarshal(rawStart, &started)
	if started.SessionID == "" {
		t.Fatalf("empty session_id: %s", string(rawStart))
	}

	// Send long command with wait_ms=220ms and progressToken; expect >= 2 heartbeats at 50ms interval + still_running=true.
	sendParams := &mcp.CallToolParams{
		Name: "shell_session_send",
		Arguments: map[string]any{
			"session_id": started.SessionID,
			"input":      longCmd,
			"wait_ms":    220,
		},
	}
	sendParams.SetProgressToken("tok-session-hb")
	sendRes, err := sess.CallTool(ctx, sendParams)
	if err != nil || sendRes.IsError {
		t.Fatalf("shell_session_send: err=%v res=%+v", err, sendRes)
	}
	var out1 struct {
		SessionID    string `json:"session_id"`
		Output       string `json:"output"`
		Running      bool   `json:"running"`
		StillRunning bool   `json:"still_running"`
		Status       string `json:"status"`
		Cursor       int64  `json:"cursor"`
	}
	raw1, _ := json.Marshal(sendRes.StructuredContent)
	_ = json.Unmarshal(raw1, &out1)
	if !out1.Running || !out1.StillRunning || out1.Status != "still_running" {
		t.Fatalf("expected still_running status while session alive, got %s", string(raw1))
	}
	if out1.Cursor <= 0 {
		t.Fatalf("expected positive monotonic cursor, got %d (%s)", out1.Cursor, string(raw1))
	}

	progMu.Lock()
	hbCount := 0
	for _, p := range progressEvents {
		if p.ProgressToken == "tok-session-hb" {
			hbCount++
		}
	}
	progMu.Unlock()
	if hbCount < 2 {
		t.Fatalf("expected >= 2 notifications/progress heartbeats at 50ms over 220ms wait, got %d", hbCount)
	}

	// Continue polling with explicit cursor until step-two arrives (lossless, no duplicate step-one).
	combined := out1.Output
	cur := out1.Cursor
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(combined, "step-two") && time.Now().Before(deadline) {
		pollRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name: "shell_session_send",
			Arguments: map[string]any{
				"session_id": started.SessionID,
				"cursor":     cur,
				"wait_ms":    250,
			},
		})
		if err != nil || pollRes.IsError {
			t.Fatalf("poll shell_session_send: err=%v res=%+v", err, pollRes)
		}
		var pOut struct {
			Output string `json:"output"`
			Cursor int64  `json:"cursor"`
		}
		rawP, _ := json.Marshal(pollRes.StructuredContent)
		_ = json.Unmarshal(rawP, &pOut)
		if pOut.Cursor < cur {
			t.Fatalf("cursor went backwards: prev=%d next=%d", cur, pOut.Cursor)
		}
		combined += pOut.Output
		cur = pOut.Cursor
	}
	if !strings.Contains(combined, "step-one") || !strings.Contains(combined, "step-two") {
		t.Fatalf("expected both step-one and step-two via cursor continuation, got %q", combined)
	}

	// Negative cursor must be rejected.
	negRes, negErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_session_send",
		Arguments: map[string]any{
			"session_id": started.SessionID,
			"cursor":     -5,
			"wait_ms":    50,
		},
	})
	if negErr == nil && (negRes == nil || !negRes.IsError) {
		t.Fatalf("expected negative cursor to be rejected")
	}

	// Close session cleanly.
	if closeRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_close",
		Arguments: map[string]any{"session_id": started.SessionID},
	}); err != nil || closeRes.IsError {
		t.Fatalf("shell_session_close: err=%v res=%+v", err, closeRes)
	}
}

func TestShellExecWaitBudgetPromotesStillRunningAndResumesLosslessly(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	tracker := tools.NewExecutionTracker()
	defer tracker.Close()

	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-exec-promo", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:                    pol,
		Transport:                 "http",
		ProgressHeartbeatInterval: 50 * time.Millisecond,
		Tracker:                   tracker,
		Registry:                  tools.NewRegistry(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}

	var progMu sync.Mutex
	var execProgress []*mcp.ProgressNotificationParams
	client := mcp.NewClient(&mcp.Implementation{Name: "exec-promo-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			progMu.Lock()
			execProgress = append(execProgress, req.Params)
			progMu.Unlock()
		},
	})
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	shName := "sh"
	cmdStr := "echo exec-part-1; sleep 0.45; echo exec-part-2"
	if runtime.GOOS == "windows" {
		shName = "cmd"
		cmdStr = "echo exec-part-1 & ping -n 2 127.0.0.1 >nul & echo exec-part-2"
	}

	callParams := &mcp.CallToolParams{
		Name: "shell_exec",
		Arguments: map[string]any{
			"shell":       shName,
			"command":     cmdStr,
			"wait_ms":     180,
			"timeout_sec": 30,
		},
	}
	callParams.SetProgressToken("tok-exec-promo")
	res, err := sess.CallTool(ctx, callParams)
	if err != nil || res.IsError {
		t.Fatalf("shell_exec(wait_ms): err=%v res=%+v", err, res)
	}

	var execOut struct {
		StillRunning bool   `json:"still_running"`
		Status       string `json:"status"`
		SessionID    string `json:"session_id"`
		Cursor       int64  `json:"cursor"`
		Stdout       string `json:"stdout"`
	}
	rawExec, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(rawExec, &execOut)
	if !execOut.StillRunning || execOut.Status != "still_running" || execOut.SessionID == "" {
		t.Fatalf("expected shell_exec to return still_running + session_id, got %s", string(rawExec))
	}

	progMu.Lock()
	gotHB := 0
	for _, p := range execProgress {
		if p.ProgressToken == "tok-exec-promo" {
			gotHB++
		}
	}
	progMu.Unlock()
	if gotHB < 3 {
		t.Fatalf("expected >= 3 progress notifications (start + heartbeats + still_running), got %d", gotHB)
	}

	// Writing stdin to a promoted one-shot shell_exec session must fail cleanly.
	writeRes, writeErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_session_send",
		Arguments: map[string]any{
			"session_id": execOut.SessionID,
			"input":      "echo nope",
			"wait_ms":    50,
		},
	})
	if writeErr == nil && (writeRes == nil || !writeRes.IsError) {
		t.Fatalf("expected stdin write to promoted shell_exec session to be rejected")
	}

	// Poll continuation with cursor until process exits.
	allOut := execOut.Stdout
	cur := execOut.Cursor
	var exited bool
	var exitCode *int
	deadline := time.Now().Add(6 * time.Second)
	for !exited && time.Now().Before(deadline) {
		pollRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name: "shell_session_send",
			Arguments: map[string]any{
				"session_id": execOut.SessionID,
				"cursor":     cur,
				"wait_ms":    300,
			},
		})
		if err != nil || pollRes.IsError {
			t.Fatalf("continuation poll failed: err=%v res=%+v", err, pollRes)
		}
		var pOut struct {
			Output       string `json:"output"`
			Running      bool   `json:"running"`
			StillRunning bool   `json:"still_running"`
			Status       string `json:"status"`
			Cursor       int64  `json:"cursor"`
			ExitCode     *int   `json:"exit_code"`
		}
		rawP, _ := json.Marshal(pollRes.StructuredContent)
		_ = json.Unmarshal(rawP, &pOut)
		allOut += pOut.Output
		cur = pOut.Cursor
		if !pOut.Running {
			exited = true
			exitCode = pOut.ExitCode
			if pOut.StillRunning || pOut.Status != "exited" {
				t.Fatalf("expected exited status once process ended, got %s", string(rawP))
			}
		}
	}
	if !exited {
		t.Fatalf("promoted shell_exec did not exit within deadline; output=%q", allOut)
	}
	if exitCode == nil || *exitCode != 0 {
		t.Fatalf("expected exit_code=0 after promoted command completion, got %v", exitCode)
	}
	if !strings.Contains(allOut, "exec-part-1") || !strings.Contains(allOut, "exec-part-2") {
		t.Fatalf("expected lossless combined output with both parts, got %q", allOut)
	}
	if strings.Count(allOut, "exec-part-1") != 1 || strings.Count(allOut, "exec-part-2") != 1 {
		t.Fatalf("expected zero duplicate output lines across cursor handoff, got %q", allOut)
	}

	// Negative wait_ms must be rejected cleanly.
	negWaitRes, negWaitErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_exec",
		Arguments: map[string]any{
			"shell":   shName,
			"command": "echo hi",
			"wait_ms": -10,
		},
	})
	if negWaitErr == nil && (negWaitRes == nil || !negWaitRes.IsError) {
		t.Fatalf("expected negative wait_ms to be rejected")
	}
}

func TestShellExecWaitBudgetNormalExitAndPromotionSpillLog(t *testing.T) {
	defer CleanupSpillFiles()

	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	cfg.Policy.MaxOutputBytes = 128
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	tracker := tools.NewExecutionTracker()
	defer tracker.Close()

	srv := mcp.NewServer(&mcp.Implementation{Name: "shell-spill-test", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{
		Policy:                    pol,
		Transport:                 "http",
		ProgressHeartbeatInterval: 50 * time.Millisecond,
		Tracker:                   tracker,
		Registry:                  tools.NewRegistry(),
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "spill-client", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	shName := "sh"
	fastCmd := "echo fast-exit-ok"
	spillCmd := "i=0; while [ $i -lt 25 ]; do echo head-padding-line-$i; i=$((i+1)); done; echo NEEDLE_MIDDLE_PRESERVED; i=0; while [ $i -lt 25 ]; do echo tail-padding-line-$i; i=$((i+1)); done; sleep 0.45; echo after-handoff-tail"
	if runtime.GOOS == "windows" {
		shName = "cmd"
		fastCmd = "echo fast-exit-ok"
		spillCmd = "for /L %i in (1,1,20) do @echo head-padding-line-%i& echo NEEDLE_MIDDLE_PRESERVED& for /L %i in (1,1,20) do @echo tail-padding-line-%i& ping -n 2 127.0.0.1 >nul & echo after-handoff-tail"
	}

	// 1. Repeated normal fast exits under wait_ms > 0 complete cleanly with exit_code=0.
	for i := 0; i < 5; i++ {
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name: "shell_exec",
			Arguments: map[string]any{
				"shell":       shName,
				"command":     fastCmd,
				"wait_ms":     5000,
				"timeout_sec": 30,
			},
		})
		if err != nil || res.IsError {
			t.Fatalf("fast wait_ms exec #%d failed: err=%v res=%+v", i, err, res)
		}
		var out struct {
			ExitCode     int    `json:"exit_code"`
			StillRunning bool   `json:"still_running"`
			Status       string `json:"status"`
			Stdout       string `json:"stdout"`
		}
		raw, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(raw, &out)
		if out.StillRunning || out.Status != "completed" || out.ExitCode != 0 || !strings.Contains(out.Stdout, "fast-exit-ok") {
			t.Fatalf("unexpected fast wait_ms output #%d: %s", i, string(raw))
		}
	}

	// 2. When initial output before wait_ms exceeds MaxOutputBytes, promotion writes a full spill log
	//    preserving middle bytes while cursor continuation streams subsequent output cleanly.
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "shell_exec",
		Arguments: map[string]any{
			"shell":       shName,
			"command":     spillCmd,
			"wait_ms":     180,
			"timeout_sec": 30,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("shell_exec spill promo failed: err=%v res=%+v", err, res)
	}
	var promo struct {
		StillRunning  bool   `json:"still_running"`
		Status        string `json:"status"`
		SessionID     string `json:"session_id"`
		Cursor        int64  `json:"cursor"`
		Truncated     bool   `json:"truncated"`
		FullOutputLog string `json:"full_output_log"`
	}
	rawPromo, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(rawPromo, &promo)
	if !promo.StillRunning || promo.Status != "still_running" || promo.SessionID == "" {
		t.Fatalf("expected still_running promotion, got %s", string(rawPromo))
	}
	if !promo.Truncated || promo.FullOutputLog == "" {
		t.Fatalf("expected truncated=true and non-empty full_output_log on large initial output, got %s", string(rawPromo))
	}
	spillBytes, err := os.ReadFile(promo.FullOutputLog)
	if err != nil {
		t.Fatalf("read full_output_log %q: %v", promo.FullOutputLog, err)
	}
	if !strings.Contains(string(spillBytes), "NEEDLE_MIDDLE_PRESERVED") {
		t.Fatalf("spill log did not preserve truncated middle needle")
	}

	// Drain remaining output via cursor until exit.
	var tail string
	cur := promo.Cursor
	var exited bool
	deadline := time.Now().Add(6 * time.Second)
	for !exited && time.Now().Before(deadline) {
		pRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name: "shell_session_send",
			Arguments: map[string]any{
				"session_id": promo.SessionID,
				"cursor":     cur,
				"wait_ms":    300,
			},
		})
		if err != nil || pRes.IsError {
			t.Fatalf("continuation poll failed: err=%v res=%+v", err, pRes)
		}
		var pOut struct {
			Output  string `json:"output"`
			Running bool   `json:"running"`
			Cursor  int64  `json:"cursor"`
		}
		rawP, _ := json.Marshal(pRes.StructuredContent)
		_ = json.Unmarshal(rawP, &pOut)
		tail += pOut.Output
		cur = pOut.Cursor
		exited = !pOut.Running
	}
	if !exited || !strings.Contains(tail, "after-handoff-tail") {
		t.Fatalf("expected exited session with after-handoff-tail, exited=%v tail=%q", exited, tail)
	}
}

func TestShellSessionCursorPaginationAndConcurrentRaceSafety(t *testing.T) {
	sess := &interactiveSession{
		id:          "sh_unit_cursor",
		doneCh:      make(chan struct{}),
		stdinClosed: true,
		promoted:    true,
	}

	// Write UTF-8 multibyte text and page through it losslessly in tiny 16-byte chunks.
	payload := "alpha-مرحبا-beta-世界-gamma-1234567890\n"
	sess.appendOutput([]byte(payload), "")

	var rebuilt strings.Builder
	var cur int64
	for steps := 0; steps < 20; steps++ {
		rd := sess.readOutput(&cur, 16)
		if !utf8.ValidString(rd.output) {
			t.Fatalf("chunk at cursor %d produced invalid UTF-8: %q", cur, rd.output)
		}
		rebuilt.WriteString(rd.output)
		cur = rd.nextCursor
		if !rd.hasMore {
			break
		}
	}
	if rebuilt.String() != payload {
		t.Fatalf("paginated cursor rebuild mismatch:\n got: %q\nwant: %q", rebuilt.String(), payload)
	}

	// Concurrent writers and cursor readers must remain race-free under -race.
	var wg sync.WaitGroup
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				sess.appendOutput([]byte("line-from-worker\n"), "stdout")
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var c int64
			for i := 0; i < 60; i++ {
				rd := sess.readOutput(&c, 64)
				c = rd.nextCursor
				_, _ = sess.progressSnapshot()
				_ = sess.hasUnread(&c)
			}
		}()
	}
	wg.Wait()
}
