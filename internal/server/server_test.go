package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/auth"
	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func TestMCPToolsAndLoopbackIsolation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""

	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
	})

	store, _ := auth.NewStore("")
	authSrv, err := auth.NewServer(auth.Options{
		Config:        cfg.Auth,
		PolicyProfile: cfg.Policy.Profile,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("auth.NewServer: %v", err)
	}

	// Verify /ui blocks proxied (tunneled) requests with 403.
	ts := httptest.NewServer(NewHTTPHandler(mcpSrv, authSrv, pol))
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/ui", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.5")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /ui proxied: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for proxied /ui, got %d", resp.StatusCode)
	}

	// Direct loopback /ui succeeds.
	resp, err = http.Get(ts.URL + "/ui")
	if err != nil {
		t.Fatalf("GET /ui direct: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for direct loopback /ui, got %d", resp.StatusCode)
	}

	// In-memory MCP client/server session test covering tools & resources.
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := mcpSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer session.Close()

	// List tools (Phase 1 + Phase 2 = 25 tools).
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(listRes.Tools) < 24 {
		t.Fatalf("expected >= 24 Phase 1+2 tools, got %d", len(listRes.Tools))
	}

	// Test screen_info, screen_capture & window_list on Windows desktop.
	if runtime.GOOS == "windows" {
		dispRes, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "screen_info",
			Arguments: map[string]any{},
		})
		if err != nil || dispRes.IsError {
			t.Fatalf("screen_info failed: err=%v res=%+v", err, dispRes)
		}

		capRes, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "screen_capture",
			Arguments: map[string]any{"max_width": 640, "quality": 60},
		})
		if err != nil || capRes.IsError {
			t.Fatalf("screen_capture failed: err=%v res=%+v", err, capRes)
		}
		if len(capRes.Content) < 2 {
			t.Fatalf("expected ImageContent + TextContent from screen_capture, got %d items", len(capRes.Content))
		}

		winRes, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "window_list",
			Arguments: map[string]any{},
		})
		if err != nil || winRes.IsError {
			t.Fatalf("window_list failed: err=%v res=%+v", err, winRes)
		}
	}

	// Test interactive shell session lifecycle.
	shellName := "sh"
	if runtime.GOOS == "windows" {
		shellName = "cmd"
	}
	startRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_start",
		Arguments: map[string]any{"shell": shellName},
	})
	if err != nil || startRes.IsError {
		t.Fatalf("shell_session_start failed: err=%v res=%+v", err, startRes)
	}
	var started struct {
		SessionID string `json:"session_id"`
	}
	bStart, _ := json.Marshal(startRes.StructuredContent)
	_ = json.Unmarshal(bStart, &started)
	if started.SessionID == "" {
		t.Fatalf("empty session_id: %s", string(bStart))
	}
	sendRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_send",
		Arguments: map[string]any{"session_id": started.SessionID, "input": "echo phase2-session-ok", "wait_ms": 600},
	})
	if err != nil || sendRes.IsError {
		t.Fatalf("shell_session_send failed: err=%v res=%+v", err, sendRes)
	}
	bSend, _ := json.Marshal(sendRes.StructuredContent)
	if !strings.Contains(string(bSend), "phase2-session-ok") {
		t.Fatalf("expected phase2-session-ok in session output, got %s", string(bSend))
	}
	if closeRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_close",
		Arguments: map[string]any{"session_id": started.SessionID},
	}); err != nil || closeRes.IsError {
		t.Fatalf("shell_session_close failed: err=%v res=%+v", err, closeRes)
	}

	// Test fs_write -> fs_edit -> fs_read roundtrip.
	tmpFile := filepath.Join(t.TempDir(), "hello.txt")
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_write",
		Arguments: map[string]any{"path": tmpFile, "content": "hello world\nsecond line\n"},
	}); err != nil || res.IsError {
		t.Fatalf("fs_write failed: err=%v res=%+v", err, res)
	}

	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_edit",
		Arguments: map[string]any{"path": tmpFile, "old_text": "world", "new_text": "harmony"},
	}); err != nil || res.IsError {
		t.Fatalf("fs_edit failed: err=%v res=%+v", err, res)
	}

	readRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_read",
		Arguments: map[string]any{"path": tmpFile},
	})
	if err != nil || readRes.IsError {
		t.Fatalf("fs_read failed: err=%v res=%+v", err, readRes)
	}
	raw, _ := json.Marshal(readRes.StructuredContent)
	if !strings.Contains(string(raw), "hello harmony") {
		t.Fatalf("expected edited content, got %s", string(raw))
	}

	// Test fs_read returning native ImageContent for PNG files.
	tmpImg := filepath.Join(t.TempDir(), "dot.png")
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	if err := os.WriteFile(tmpImg, pngBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write test png: %v", err)
	}
	imgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "fs_read",
		Arguments: map[string]any{"path": tmpImg},
	})
	if err != nil || imgRes.IsError {
		t.Fatalf("fs_read image failed: err=%v res=%+v", err, imgRes)
	}
	if len(imgRes.Content) < 2 {
		t.Fatalf("expected ImageContent + TextContent from fs_read(png), got %d items", len(imgRes.Content))
	}

	// Test shell_exec.
	shRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_exec",
		Arguments: map[string]any{"command": "echo harmony-mcp-ok"},
	})
	if err != nil || shRes.IsError {
		t.Fatalf("shell_exec failed: err=%v res=%+v", err, shRes)
	}
	shRaw, _ := json.Marshal(shRes.StructuredContent)
	if !strings.Contains(string(shRaw), "harmony-mcp-ok") {
		t.Fatalf("unexpected shell_exec output: %s", string(shRaw))
	}

	// Test system_info.
	sysRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "system_info",
		Arguments: map[string]any{},
	})
	if err != nil || sysRes.IsError {
		t.Fatalf("system_info failed: err=%v res=%+v", err, sysRes)
	}

	// Test native OOXML office_create -> office_edit -> office_inspect -> office_read roundtrip via NewMCPServer.
	tmpDocx := filepath.Join(t.TempDir(), "server_roundtrip.docx")
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "office_create",
		Arguments: map[string]any{"path": tmpDocx, "title": "Server Roundtrip", "paragraphs": []string{"مرحبا من هارموني"}},
	}); err != nil || res.IsError {
		t.Fatalf("office_create failed: err=%v res=%+v", err, res)
	}
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "office_edit",
		Arguments: map[string]any{"path": tmpDocx, "action": "append_paragraph", "text": "Second paragraph"},
	}); err != nil || res.IsError {
		t.Fatalf("office_edit failed: err=%v res=%+v", err, res)
	}
	officeReadRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "office_read",
		Arguments: map[string]any{"path": tmpDocx},
	})
	if err != nil || officeReadRes.IsError {
		t.Fatalf("office_read failed: err=%v res=%+v", err, officeReadRes)
	}
	officeRaw, _ := json.Marshal(officeReadRes.StructuredContent)
	if !strings.Contains(string(officeRaw), "مرحبا من هارموني") || !strings.Contains(string(officeRaw), "Second paragraph") {
		t.Fatalf("unexpected office_read output: %s", string(officeRaw))
	}

	// Test 100%-offline Quran metadata (including 15th Sajdah 22:77) and grounding nonce via NewMCPServer.
	qMetaRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "quran_metadata",
		Arguments: map[string]any{"reference": "22:77"},
	})
	if err != nil || qMetaRes.IsError {
		t.Fatalf("quran_metadata failed: err=%v res=%+v", err, qMetaRes)
	}
	qMetaRaw, _ := json.Marshal(qMetaRes.StructuredContent)
	if !strings.Contains(string(qMetaRaw), `"is_sajdah":true`) || !strings.Contains(string(qMetaRaw), `"22:77"`) {
		t.Fatalf("expected 15th Sajdah 22:77 in quran_metadata output: %s", string(qMetaRaw))
	}
	qGndRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "quran_grounding_rules",
		Arguments: map[string]any{},
	})
	if err != nil || qGndRes.IsError {
		t.Fatalf("quran_grounding_rules failed: err=%v res=%+v", err, qGndRes)
	}
	qGndRaw, _ := json.Marshal(qGndRes.StructuredContent)
	if !strings.Contains(string(qGndRaw), `"grounding_nonce":"gnd-`) {
		t.Fatalf("expected gnd- nonce in quran_grounding_rules output: %s", string(qGndRaw))
	}
}

func newTestSession(t *testing.T, mutate func(*config.Config)) *mcp.ClientSession {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	if mutate != nil {
		mutate(cfg)
	}
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	t.Cleanup(func() { _ = pol.Close() })

	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
	})
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := mcpSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestBatchToolAndCompactList(t *testing.T) {
	ctx := context.Background()
	session := newTestSession(t, nil)

	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tl := range listRes.Tools {
		if tl.OutputSchema != nil {
			t.Fatalf("tool %s still advertises outputSchema", tl.Name)
		}
		if tl.Annotations != nil && tl.Annotations.Title != "" {
			t.Fatalf("tool %s still duplicates annotations.title", tl.Name)
		}
	}

	tmpFile := filepath.Join(t.TempDir(), "batch.txt")
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "fs_write", "args": map[string]any{"path": tmpFile, "content": "batched-content"}},
				{"tool": "fs_read", "args": map[string]any{"path": tmpFile}},
				{"tool": "does_not_exist", "args": map[string]any{}},
			},
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("batch failed: err=%v res=%+v", err, res)
	}
	var out struct {
		Results []struct {
			Tool   string          `json:"tool"`
			OK     bool            `json:"ok"`
			Output json.RawMessage `json:"output"`
			Error  string          `json:"error"`
		} `json:"results"`
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode batch output: %v (%s)", err, string(raw))
	}
	if len(out.Results) != 3 {
		t.Fatalf("expected 3 batch results, got %d", len(out.Results))
	}
	if !out.Results[0].OK || !out.Results[1].OK || out.Results[2].OK {
		t.Fatalf("unexpected batch ok flags: %s", string(raw))
	}
	if !strings.Contains(string(out.Results[1].Output), "batched-content") {
		t.Fatalf("expected fs_read output in batch result, got %s", string(out.Results[1].Output))
	}
	if !strings.Contains(out.Results[2].Error, "unknown or unavailable tool") {
		t.Fatalf("expected unknown tool error, got %q", out.Results[2].Error)
	}

	nested, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "batch",
		Arguments: map[string]any{"calls": []map[string]any{{"tool": "batch", "args": map[string]any{}}}},
	})
	if err == nil && !nested.IsError {
		t.Fatalf("expected nested batch to fail")
	}

	nestedRead, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "batch",
		Arguments: map[string]any{"calls": []map[string]any{{"tool": "batch_read", "args": map[string]any{}}}},
	})
	if err == nil && !nestedRead.IsError {
		t.Fatalf("expected nesting batch_read inside batch to fail")
	}

	// batch_read runs read-only tools without write permissions and rejects write/exec tools.
	readBatchRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch_read",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "fs_read", "args": map[string]any{"path": tmpFile}},
				{"tool": "fs_write", "args": map[string]any{"path": tmpFile, "content": "overwritten"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("batch_read call: %v", err)
	}
	readBatchOut := decodeBatchResults(t, readBatchRes)
	if len(readBatchOut.Results) != 2 {
		t.Fatalf("expected 2 batch_read results, got %d", len(readBatchOut.Results))
	}
	if !readBatchOut.Results[0].OK || !strings.Contains(string(readBatchOut.Results[0].Output), "batched-content") {
		t.Fatalf("expected fs_read to succeed in batch_read, got %+v", readBatchOut.Results[0])
	}
	if readBatchOut.Results[1].OK || !strings.Contains(readBatchOut.Results[1].Error, "not read-only") {
		t.Fatalf("expected fs_write to be rejected in batch_read, got %+v", readBatchOut.Results[1])
	}
	gotAfterReadBatch, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("read temp file after batch_read: %v", err)
	}
	if string(gotAfterReadBatch) != "batched-content" {
		t.Fatalf("batch_read modified file: %q", string(gotAfterReadBatch))
	}
}

func TestReadOnlyProfileHidesDisallowedTools(t *testing.T) {
	ctx := context.Background()
	session := newTestSession(t, func(cfg *config.Config) {
		cfg.Policy.Profile = config.ProfileReadOnly
	})
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	seen := map[string]bool{}
	for _, tl := range listRes.Tools {
		seen[tl.Name] = true
	}
	for _, hidden := range []string{"batch", "fs_write", "fs_edit", "fs_manage", "office_create", "office_edit", "shell_exec", "shell_session_start", "mouse_action", "keyboard_action", "gui_batch", "app_launch", "process_kill"} {
		if seen[hidden] {
			t.Fatalf("readonly profile should hide %s from tools/list", hidden)
		}
	}
	for _, visible := range []string{"fs_read", "fs_list", "fs_search", "office_inspect", "office_read", "quran_grounding_rules", "quran_lookup_ayah", "quran_verify_quote", "quran_search_offline", "quran_metadata", "ui_inspect", "screen_capture", "window_list", "batch_read"} {
		if !seen[visible] {
			t.Fatalf("readonly profile should keep %s in tools/list", visible)
		}
	}
	if len(listRes.Tools) >= 24 {
		t.Fatalf("expected readonly tools/list to be small, got %d tools", len(listRes.Tools))
	}
}

func TestDisabledToolsHidden(t *testing.T) {
	ctx := context.Background()
	session := newTestSession(t, func(cfg *config.Config) {
		cfg.Policy.DisabledTools = []string{"shell_exec"}
	})
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tl := range listRes.Tools {
		if tl.Name == "shell_exec" {
			t.Fatalf("disabled tool shell_exec should not be listed")
		}
	}
}

type batchResultView struct {
	Results []struct {
		Tool   string          `json:"tool"`
		OK     bool            `json:"ok"`
		Output json.RawMessage `json:"output"`
		Error  string          `json:"error"`
	} `json:"results"`
}

func decodeBatchResults(t *testing.T, res *mcp.CallToolResult) batchResultView {
	t.Helper()
	if res == nil || res.IsError {
		t.Fatalf("batch call failed: %+v", res)
	}
	var out batchResultView
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode batch output: %v (%s)", err, string(raw))
	}
	return out
}

func TestBatchReadOnlyProfile(t *testing.T) {
	ctx := context.Background()
	session := newTestSession(t, func(cfg *config.Config) {
		cfg.Policy.Profile = config.ProfileReadOnly
	})

	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var batchReadTool *mcp.Tool
	for _, tl := range listRes.Tools {
		if tl.Name == "batch_read" {
			batchReadTool = tl
		}
		if tl.Name == "batch" {
			t.Fatalf("write batch tool should be hidden in readonly profile")
		}
	}
	if batchReadTool == nil || batchReadTool.Annotations == nil {
		t.Fatalf("batch_read tool missing annotations in readonly profile")
	}
	if !batchReadTool.Annotations.ReadOnlyHint {
		t.Fatalf("batch_read should be ReadOnlyHint=true")
	}
	if batchReadTool.Annotations.DestructiveHint == nil || *batchReadTool.Annotations.DestructiveHint {
		t.Fatalf("batch_read should be DestructiveHint=false")
	}

	tmpFile := filepath.Join(t.TempDir(), "ro.txt")
	if err := os.WriteFile(tmpFile, []byte("readonly-content"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch_read",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "fs_read", "args": map[string]any{"path": tmpFile}},
				{"tool": "fs_write", "args": map[string]any{"path": tmpFile, "content": "nope"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("batch readonly call: %v", err)
	}
	out := decodeBatchResults(t, res)
	if len(out.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(out.Results))
	}
	if !out.Results[0].OK || !strings.Contains(string(out.Results[0].Output), "readonly-content") {
		t.Fatalf("expected fs_read to succeed in readonly batch, got %+v", out.Results[0])
	}
	if out.Results[1].OK || !strings.Contains(out.Results[1].Error, "unknown or unavailable tool") {
		t.Fatalf("expected fs_write to be rejected in readonly batch, got %+v", out.Results[1])
	}
	got, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("read temp file: %v", err)
	}
	if string(got) != "readonly-content" {
		t.Fatalf("readonly batch modified file: %q", string(got))
	}
}

func TestBatchDisabledToolRejected(t *testing.T) {
	ctx := context.Background()
	session := newTestSession(t, func(cfg *config.Config) {
		cfg.Policy.DisabledTools = []string{"shell_exec"}
	})
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "shell_exec", "args": map[string]any{"command": "echo should-not-run"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("batch call: %v", err)
	}
	out := decodeBatchResults(t, res)
	if len(out.Results) != 1 || out.Results[0].OK || !strings.Contains(out.Results[0].Error, "unknown or unavailable tool") {
		t.Fatalf("expected disabled tool to be rejected via batch, got %+v", out.Results)
	}
}

func TestBatchValidationStopOnErrorAndImages(t *testing.T) {
	ctx := context.Background()
	session := newTestSession(t, nil)
	tmpFile := filepath.Join(t.TempDir(), "exists.txt")
	if err := os.WriteFile(tmpFile, []byte("fine"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	// Required-field schema validation applies to batch subcalls.
	badArgs, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "clipboard_set", "args": map[string]any{}},
			},
		},
	})
	if err != nil {
		t.Fatalf("batch bad args call: %v", err)
	}
	badOut := decodeBatchResults(t, badArgs)
	if len(badOut.Results) != 1 || badOut.Results[0].OK || !strings.Contains(badOut.Results[0].Error, "validating arguments for clipboard_set") {
		t.Fatalf("expected schema validation failure for clipboard_set {}, got %+v", badOut.Results)
	}

	// stop_on_error halts after the first failure.
	stopRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch",
		Arguments: map[string]any{
			"stop_on_error": true,
			"calls": []map[string]any{
				{"tool": "fs_read", "args": map[string]any{"path": filepath.Join(t.TempDir(), "missing.txt")}},
				{"tool": "fs_read", "args": map[string]any{"path": tmpFile}},
			},
		},
	})
	if err != nil {
		t.Fatalf("batch stop_on_error call: %v", err)
	}
	stopOut := decodeBatchResults(t, stopRes)
	if len(stopOut.Results) != 1 || stopOut.Results[0].OK {
		t.Fatalf("expected stop_on_error to halt after first failure, got %+v", stopOut.Results)
	}

	// Invalid trailing entries are rejected before any earlier call runs.
	blockedPath := filepath.Join(t.TempDir(), "must-not-exist.txt")
	preRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "fs_write", "args": map[string]any{"path": blockedPath, "content": "written"}},
				{"tool": ""},
			},
		},
	})
	if err == nil && (preRes == nil || !preRes.IsError) {
		t.Fatalf("expected batch with blank trailing tool to fail")
	}
	if _, statErr := os.Stat(blockedPath); !os.IsNotExist(statErr) {
		t.Fatalf("batch ran earlier call before rejecting invalid trailing entry")
	}

	// Images returned by subcalls are forwarded with the batch response.
	tmpImg := filepath.Join(t.TempDir(), "batch-dot.png")
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	if err := os.WriteFile(tmpImg, pngBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	imgRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "batch",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "fs_read", "args": map[string]any{"path": tmpImg}},
			},
		},
	})
	if err != nil {
		t.Fatalf("batch image call: %v", err)
	}
	imgOut := decodeBatchResults(t, imgRes)
	if len(imgOut.Results) != 1 || !imgOut.Results[0].OK {
		t.Fatalf("expected image subcall to succeed, got %+v", imgOut.Results)
	}
	foundImage := false
	for _, c := range imgRes.Content {
		if _, ok := c.(*mcp.ImageContent); ok {
			foundImage = true
		}
	}
	if !foundImage {
		t.Fatalf("expected batch response to forward ImageContent, got %d content items", len(imgRes.Content))
	}
}

func TestShellSessionEarlyReturn(t *testing.T) {
	ctx := context.Background()
	session := newTestSession(t, nil)

	startSession := func() string {
		t.Helper()
		sh := "sh"
		if runtime.GOOS == "windows" {
			sh = "cmd"
		}
		startRes, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "shell_session_start",
			Arguments: map[string]any{"shell": sh},
		})
		if err != nil || startRes.IsError {
			t.Fatalf("shell_session_start failed: err=%v res=%+v", err, startRes)
		}
		var started struct {
			SessionID string `json:"session_id"`
		}
		raw, _ := json.Marshal(startRes.StructuredContent)
		if err := json.Unmarshal(raw, &started); err != nil || started.SessionID == "" {
			t.Fatalf("bad session start output: %s", string(raw))
		}
		return started.SessionID
	}

	// Exiting the process wakes the send immediately despite a long wait_ms.
	exitID := startSession()
	start := time.Now()
	exitRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_send",
		Arguments: map[string]any{"session_id": exitID, "input": "exit", "wait_ms": 10000},
	})
	if err != nil || exitRes.IsError {
		t.Fatalf("shell_session_send exit failed: err=%v res=%+v", err, exitRes)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("send on exited session waited too long: %v", elapsed)
	}
	exitRaw, _ := json.Marshal(exitRes.StructuredContent)
	if !strings.Contains(string(exitRaw), `"running":false`) {
		t.Fatalf("expected running=false after exit, got %s", string(exitRaw))
	}
	if closeRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_close",
		Arguments: map[string]any{"session_id": exitID},
	}); err != nil || closeRes.IsError {
		t.Fatalf("shell_session_close failed: err=%v res=%+v", err, closeRes)
	}

	// A read-only poll returns already-buffered output without waiting the full wait_ms.
	pollID := startSession()
	defer func() {
		_, _ = session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "shell_session_close",
			Arguments: map[string]any{"session_id": pollID},
		})
	}()
	delayCmd := "sleep 1 && echo poll-ready"
	if runtime.GOOS == "windows" {
		delayCmd = "ping -n 2 127.0.0.1 >nul & echo poll-ready"
	}
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_send",
		Arguments: map[string]any{"session_id": pollID, "input": delayCmd, "wait_ms": 50},
	}); err != nil || res.IsError {
		t.Fatalf("shell_session_send delayed command failed: err=%v res=%+v", err, res)
	}
	time.Sleep(2 * time.Second)
	pollStart := time.Now()
	pollRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "shell_session_send",
		Arguments: map[string]any{"session_id": pollID, "wait_ms": 10000},
	})
	if err != nil || pollRes.IsError {
		t.Fatalf("shell_session_send poll failed: err=%v res=%+v", err, pollRes)
	}
	if elapsed := time.Since(pollStart); elapsed > 2*time.Second {
		t.Fatalf("read-only poll with buffered output waited too long: %v", elapsed)
	}
	pollRaw, _ := json.Marshal(pollRes.StructuredContent)
	if !strings.Contains(string(pollRaw), "poll-ready") {
		t.Fatalf("expected buffered poll-ready output, got %s", string(pollRaw))
	}
}

func TestAllowedHostMiddlewareLANAndTailnet(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, _ := policy.New(cfg.Policy)
	defer pol.Close()
	store, _ := auth.NewStore("")
	authSrv, _ := auth.NewServer(auth.Options{Config: cfg.Auth, PolicyProfile: cfg.Policy.Profile, Store: store})
	mcpSrv := NewMCPServer(tools.Dependencies{Policy: pol, Platform: platform.New(), Transport: "http"})

	// Default handler rejects RFC1918 Host headers (fail-closed!).
	strictH := NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, HTTPOptions{})
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	req.Host = "192.168.1.42:8765"
	rec := httptest.NewRecorder()
	strictH.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for LAN host when AllowLAN=false, got %d", rec.Code)
	}

	// LAN-enabled handler passes allowedHostMiddleware for RFC1918, CGNAT, .local, .ts.net (reaching Bearer 401),
	// while still rejecting public attacker domains with 403!
	lanH := NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, HTTPOptions{AllowLAN: true, AllowTailnet: true})
	for _, host := range []string{"192.168.1.42:8765", "10.0.0.8:8765", "100.64.1.9:8765", "workstation.local:8765", "pc.tailnet.ts.net"} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
		r.Host = host
		w := httptest.NewRecorder()
		lanH.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected host %q to pass host allowlist and reach Bearer 401, got %d", host, w.Code)
		}
	}
	badReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	badReq.Host = "attacker.example.com"
	badRec := httptest.NewRecorder()
	lanH.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for public domain even when AllowLAN=true, got %d", badRec.Code)
	}
}

func TestControlSSEPauseCancelAllAndQRSVG(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, _ := policy.New(cfg.Policy)
	defer pol.Close()

	store, _ := auth.NewStore("")
	authSrv, _ := auth.NewServer(auth.Options{Config: cfg.Auth, PolicyProfile: cfg.Policy.Profile, Store: store})
	events := NewEventBroker()
	tracker := tools.NewExecutionTracker()
	pol.SetOnPauseChange(func(paused bool) {
		events.PublishPause(paused)
	})

	var cancelHookCalled bool
	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
		Tracker:   tracker,
	})
	handler := NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, HTTPOptions{
		AllowLAN:       true,
		LANURL:         "https://192.168.1.50:8765",
		TLSFingerprint: "test-fp-123",
		Handle:         "pc",
		Events:         events,
		Tracker:        tracker,
		OnCancelAll:    func() { cancelHookCalled = true },
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// 1. Loopback /api/qr.svg serves a valid SVG QR code.
	qrResp, err := http.Get(ts.URL + "/api/qr.svg")
	if err != nil {
		t.Fatalf("GET /api/qr.svg: %v", err)
	}
	var qrBuf bytes.Buffer
	_, _ = qrBuf.ReadFrom(qrResp.Body)
	qrResp.Body.Close()
	if qrResp.StatusCode != http.StatusOK || !strings.Contains(qrBuf.String(), "<svg ") {
		t.Fatalf("unexpected /api/qr.svg response: status=%d body=%q", qrResp.StatusCode, qrBuf.String()[:min(80, qrBuf.Len())])
	}

	// 2. Pair via POST /oauth/pair to get a Bearer token.
	pin, _ := authSrv.PairingSecret()
	pairBody, _ := json.Marshal(map[string]any{"pin": pin, "client_name": "Harmony Android"})
	pairResp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(pairBody))
	if err != nil || pairResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/pair failed: err=%v resp=%+v", err, pairResp)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(pairResp.Body).Decode(&tok)
	pairResp.Body.Close()

	// 3. Connect Bearer-authenticated GET /api/v1/events SSE stream!
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/v1/events", nil)
	sseReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/v1/events: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /api/v1/events, got %d", sseResp.StatusCode)
	}

	evCh := make(chan ControlEvent, 8)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") {
				var ev ControlEvent
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
					evCh <- ev
				}
			}
		}
	}()

	// Initial "connected" event arrives immediately.
	select {
	case ev := <-evCh:
		if ev.Type != "connected" {
			t.Fatalf("expected connected SSE event first, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for connected SSE event")
	}

	// 4. POST /api/v1/control pause -> flips policy and broadcasts pause_changed SSE!
	ctrlReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/control", strings.NewReader(`{"action":"pause"}`))
	ctrlReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	ctrlReq.Header.Set("Content-Type", "application/json")
	ctrlResp, err := http.DefaultClient.Do(ctrlReq)
	if err != nil || ctrlResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/control pause failed: err=%v resp=%+v", err, ctrlResp)
	}
	ctrlResp.Body.Close()
	if !pol.Paused() {
		t.Fatalf("expected pol.Paused() == true after control pause")
	}
	select {
	case ev := <-evCh:
		if ev.Type != "pause_changed" || ev.Paused == nil || !*ev.Paused {
			t.Fatalf("expected pause_changed(true) SSE event, got %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for pause_changed SSE event")
	}

	// 5. POST /api/v1/control cancel_all cancels tracked active jobs + invokes OnCancelAll!
	jobCtx, jobDone := tracker.Start(context.Background())
	defer jobDone()

	cancelReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/control", strings.NewReader(`{"action":"cancel_all"}`))
	cancelReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	cancelReq.Header.Set("Content-Type", "application/json")
	cancelResp, err := http.DefaultClient.Do(cancelReq)
	if err != nil || cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/control cancel_all failed: err=%v resp=%+v", err, cancelResp)
	}
	cancelResp.Body.Close()

	select {
	case <-jobCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("expected tracked job context to be cancelled by cancel_all")
	}
	if !cancelHookCalled {
		t.Fatalf("expected OnCancelAll hook to be called")
	}
}

func TestLiveProgressNotificationsOnShellAndBatch(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, _ := policy.New(cfg.Policy)
	defer pol.Close()

	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
		Headless:  true,
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := mcpSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}

	var mu sync.Mutex
	var got []*mcp.ProgressNotificationParams
	client := mcp.NewClient(&mcp.Implementation{Name: "progress-test", Version: "1.0.0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			got = append(got, req.Params)
			mu.Unlock()
		},
	})
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// shell_exec emits notifications/progress when progressToken is provided.
	shParams := &mcp.CallToolParams{
		Name:      "shell_exec",
		Arguments: map[string]any{"command": "echo live-progress-ok"},
	}
	shParams.SetProgressToken("tok-sh-1")
	res, err := sess.CallTool(ctx, shParams)
	if err != nil || res.IsError {
		t.Fatalf("shell_exec failed: err=%v res=%+v", err, res)
	}

	// batch_read emits determinate progress for each step.
	brParams := &mcp.CallToolParams{
		Name: "batch_read",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "system_info", "args": map[string]any{}},
				{"tool": "system_info", "args": map[string]any{}},
			},
		},
	}
	brParams.SetProgressToken("tok-br-1")
	brRes, err := sess.CallTool(ctx, brParams)
	if err != nil || brRes.IsError {
		t.Fatalf("batch_read failed: err=%v res=%+v", err, brRes)
	}

	mu.Lock()
	var shCount, brCount int
	for _, p := range got {
		switch p.ProgressToken {
		case "tok-sh-1":
			shCount++
		case "tok-br-1":
			brCount++
		}
	}
	mu.Unlock()

	if shCount < 1 {
		t.Fatalf("expected >= 1 shell_exec progress notifications, got %d", shCount)
	}
	if brCount < 2 {
		t.Fatalf("expected >= 2 batch_read progress notifications, got %d", brCount)
	}
}

func TestHeadlessModeHidesDesktopGUITools(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, _ := policy.New(cfg.Policy)
	defer pol.Close()

	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
		Headless:  true,
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := mcpSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "headless-test", Version: "1.0.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	listRes, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	seen := map[string]bool{}
	for _, tl := range listRes.Tools {
		seen[tl.Name] = true
	}

	// All 9+ Windows GUI / window tools must be hidden in --headless mode.
	for _, hidden := range []string{
		"screen_info", "screen_capture", "mouse_action", "keyboard_action",
		"gui_batch", "ui_inspect", "ui_click", "window_list", "window_manage", "app_launch",
	} {
		if seen[hidden] {
			t.Fatalf("--headless mode must hide GUI tool %q", hidden)
		}
	}

	// Core server tools must stay available!
	for _, visible := range []string{
		"shell_exec", "shell_session_start", "process_list", "process_kill",
		"fs_read", "fs_write", "fs_edit", "fs_list", "fs_search", "fs_manage",
		"office_inspect", "office_read", "office_create", "office_edit",
		"system_info", "batch_read", "batch",
	} {
		if !seen[visible] {
			t.Fatalf("--headless mode must keep core tool %q", visible)
		}
	}
}

func TestDashboardCSRFProtectionAndRemoteKillSwitchIsolation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	store, _ := auth.NewStore("")
	authSrv, _ := auth.NewServer(auth.Options{Config: cfg.Auth, PolicyProfile: cfg.Policy.Profile, Store: store})
	tracker := tools.NewExecutionTracker()
	mcpSrv := NewMCPServer(tools.Dependencies{Policy: pol, Platform: platform.New(), Transport: "http", Tracker: tracker})
	ts := httptest.NewServer(NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, HTTPOptions{Tracker: tracker}))
	defer ts.Close()

	// 1. Cross-origin simple text/plain CSRF to /api/pause, /api/cancel, /api/revoke must return 403!
	for _, ep := range []struct {
		path string
		body string
	}{
		{"/api/pause", `{"paused":true}`},
		{"/api/cancel", ``},
		{"/api/revoke", ``},
	} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+ep.path, strings.NewReader(ep.body))
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Content-Type", "text/plain")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("CSRF %s: %v", ep.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for cross-origin CSRF on %s, got %d", ep.path, resp.StatusCode)
		}

		// Even without Origin header, missing X-Harmony-Dashboard-Token must return 403!
		reqNoTok, _ := http.NewRequest(http.MethodPost, ts.URL+ep.path, strings.NewReader(ep.body))
		reqNoTok.Header.Set("Content-Type", "application/json")
		respNoTok, _ := http.DefaultClient.Do(reqNoTok)
		respNoTok.Body.Close()
		if respNoTok.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for missing CSRF token on %s, got %d", ep.path, respNoTok.StatusCode)
		}
	}
	if pol.Paused() {
		t.Fatalf("cross-origin CSRF mutated paused state")
	}

	// 2. Legitimate local /ui dashboard extracts embedded CSRF token and can pause/resume!
	uiResp, err := http.Get(ts.URL + "/ui")
	if err != nil {
		t.Fatalf("GET /ui: %v", err)
	}
	var uiBuf bytes.Buffer
	_, _ = uiBuf.ReadFrom(uiResp.Body)
	uiResp.Body.Close()
	m := regexp.MustCompile(`name="harmony-csrf" content="([a-f0-9]+)"`).FindStringSubmatch(uiBuf.String())
	if len(m) < 2 {
		t.Fatalf("CSRF token meta tag not found in /ui HTML")
	}
	csrfTok := m[1]

	pauseReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/pause", strings.NewReader(`{"paused":true}`))
	pauseReq.Header.Set("Content-Type", "application/json")
	pauseReq.Header.Set("X-Harmony-Dashboard-Token", csrfTok)
	pauseReq.Header.Set("Origin", ts.URL)
	pauseReq.Header.Set("Sec-Fetch-Site", "same-origin")
	pauseResp, err := http.DefaultClient.Do(pauseReq)
	if err != nil {
		t.Fatalf("legit POST /api/pause: %v", err)
	}
	pauseResp.Body.Close()
	if pauseResp.StatusCode != http.StatusOK || !pol.Paused() {
		t.Fatalf("expected legit dashboard pause to succeed, status=%d paused=%v", pauseResp.StatusCode, pol.Paused())
	}

	// 3. Remote Bearer client must NOT be allowed to disarm the host Emergency Kill-Switch via /api/v1/control resume!
	pin, _ := authSrv.PairingSecret()
	pairBody, _ := json.Marshal(map[string]any{"pin": pin, "client_name": "RemoteClient"})
	pairResp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(pairBody))
	if err != nil || pairResp.StatusCode != http.StatusOK {
		t.Fatalf("pair failed: err=%v resp=%+v", err, pairResp)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(pairResp.Body).Decode(&tok)
	pairResp.Body.Close()

	resumeReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/control", strings.NewReader(`{"action":"resume"}`))
	resumeReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	resumeReq.Header.Set("Content-Type", "application/json")
	resumeResp, err := http.DefaultClient.Do(resumeReq)
	if err != nil {
		t.Fatalf("POST /api/v1/control resume: %v", err)
	}
	resumeResp.Body.Close()
	if resumeResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for remote /api/v1/control resume, got %d", resumeResp.StatusCode)
	}
	if !pol.Paused() {
		t.Fatalf("remote client disarmed host Emergency Kill-Switch!")
	}

	// 4. Readonly profile must reject /api/v1/control pause and cancel_all as well!
	roCfg := config.DefaultConfig()
	roCfg.Policy.Profile = config.ProfileReadOnly
	roCfg.Policy.AuditLogPath = ""
	roPol, _ := policy.New(roCfg.Policy)
	defer roPol.Close()
	roStore, _ := auth.NewStore("")
	roAuth, _ := auth.NewServer(auth.Options{Config: roCfg.Auth, PolicyProfile: roCfg.Policy.Profile, Store: roStore})
	roSrv := NewMCPServer(tools.Dependencies{Policy: roPol, Platform: platform.New(), Transport: "http"})
	roTS := httptest.NewServer(NewHTTPHandlerWithOptions(roSrv, roAuth, roPol, HTTPOptions{}))
	defer roTS.Close()

	roPIN, _ := roAuth.PairingSecret()
	roPairBody, _ := json.Marshal(map[string]any{"pin": roPIN, "client_name": "ReadOnlyPhone"})
	roPairResp, _ := http.Post(roTS.URL+"/oauth/pair", "application/json", bytes.NewReader(roPairBody))
	var roTok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(roPairResp.Body).Decode(&roTok)
	roPairResp.Body.Close()

	for _, act := range []string{"pause", "cancel_all", "resume"} {
		r, _ := http.NewRequest(http.MethodPost, roTS.URL+"/api/v1/control", strings.NewReader(`{"action":"`+act+`"}`))
		r.Header.Set("Authorization", "Bearer "+roTok.AccessToken)
		r.Header.Set("Content-Type", "application/json")
		w, _ := http.DefaultClient.Do(r)
		w.Body.Close()
		if w.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for readonly /api/v1/control %s, got %d", act, w.StatusCode)
		}
	}

	// 5. EventBroker caps active subscribers to prevent unbounded map growth.
	broker := NewEventBroker()
	var unsubs []func()
	for i := 0; i < maxSSESubscribers; i++ {
		_, unsub, ok := broker.TrySubscribe()
		if !ok {
			t.Fatalf("expected subscribe #%d to succeed", i+1)
		}
		unsubs = append(unsubs, unsub)
	}
	if _, _, ok := broker.TrySubscribe(); ok {
		t.Fatalf("expected subscriber #%d to be rejected at cap", maxSSESubscribers+1)
	}
	for _, u := range unsubs {
		u()
	}
}

func TestStreamableHTTPSSEProgressHeartbeatAndStillRunningCursor(t *testing.T) {
	for _, stateful := range []bool{false, true} {
		mode := "stateless"
		if stateful {
			mode = "stateful"
		}
		t.Run(mode, func(t *testing.T) {
			runStreamableHTTPSSEProgressTest(t, stateful)
		})
	}
}

func runStreamableHTTPSSEProgressTest(t *testing.T, stateful bool) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	store, _ := auth.NewStore("")
	authSrv, err := auth.NewServer(auth.Options{
		Config:        cfg.Auth,
		PolicyProfile: cfg.Policy.Profile,
		Store:         store,
	})
	if err != nil {
		t.Fatalf("auth.NewServer: %v", err)
	}

	tracker := tools.NewExecutionTracker()
	defer tracker.Close()

	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:                    pol,
		Platform:                  platform.New(),
		Transport:                 "http",
		Headless:                  true,
		ProgressHeartbeatInterval: 50 * time.Millisecond,
		Tracker:                   tracker,
	})
	ts := httptest.NewServer(NewHTTPHandlerWithOptions(mcpSrv, authSrv, pol, HTTPOptions{
		Stateful:        stateful,
		Tracker:         tracker,
		StreamKeepAlive: 5 * time.Second,
	}))
	defer ts.Close()

	// Pair to obtain a valid OAuth 2.1 Bearer access token.
	pin, _ := authSrv.PairingSecret()
	pairBody, _ := json.Marshal(map[string]any{"pin": pin, "client_name": "Harmony Android"})
	pairResp, err := http.Post(ts.URL+"/oauth/pair", "application/json", bytes.NewReader(pairBody))
	if err != nil || pairResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/pair failed: err=%v resp=%+v", err, pairResp)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(pairResp.Body).Decode(&tok)
	pairResp.Body.Close()

	type sseProgressFrame struct {
		ProgressToken any     `json:"progressToken"`
		Progress      float64 `json:"progress"`
		Total         float64 `json:"total"`
		Message       string  `json:"message"`
	}

	var mcpSessionID string
	postMCP := func(reqID int, method string, params map[string]any) (progress []sseProgressFrame, rpcResult json.RawMessage) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      reqID,
			"method":  method,
			"params":  params,
		})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if mcpSessionID != "" {
			req.Header.Set("Mcp-Session-Id", mcpSessionID)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp (%s): %v", method, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := json.Marshal(resp.Header)
			t.Fatalf("POST /mcp (%s) status=%d headers=%s", method, resp.StatusCode, string(raw))
		}
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			mcpSessionID = sid
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
			t.Fatalf("expected Streamable HTTP text/event-stream response, got Content-Type=%q", ct)
		}

		// Parse SSE events incrementally, mirroring Harmony Android McpProtocol.kt readSseStream().
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		var dataLines []string
		flushEvent := func() {
			if len(dataLines) == 0 {
				return
			}
			payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
			dataLines = dataLines[:0]
			if payload == "" {
				return
			}
			var msg struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      any             `json:"id"`
				Method  string          `json:"method"`
				Params  json.RawMessage `json:"params"`
				Result  json.RawMessage `json:"result"`
				Error   json.RawMessage `json:"error"`
			}
			if err := json.Unmarshal([]byte(payload), &msg); err != nil {
				t.Fatalf("invalid JSON-RPC SSE payload: %v (%s)", err, payload)
			}
			if msg.Method == "notifications/progress" {
				var p sseProgressFrame
				if err := json.Unmarshal(msg.Params, &p); err != nil {
					t.Fatalf("invalid notifications/progress params: %v (%s)", err, string(msg.Params))
				}
				progress = append(progress, p)
			}
			if len(msg.Error) > 0 {
				t.Fatalf("JSON-RPC error on %s: %s", method, string(msg.Error))
			}
			if len(msg.Result) > 0 {
				rpcResult = msg.Result
			}
		}
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				flushEvent()
				continue
			}
			if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		flushEvent()
		if err := sc.Err(); err != nil {
			t.Fatalf("SSE scanner error: %v", err)
		}
		if len(rpcResult) == 0 {
			t.Fatalf("missing JSON-RPC result in SSE stream for %s", method)
		}
		return progress, rpcResult
	}

	if stateful {
		_, _ = postMCP(1, "initialize", map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "Harmony Android", "version": "4.1.0"},
		})
		if mcpSessionID == "" {
			t.Fatalf("expected Mcp-Session-Id header in stateful mode")
		}
	}

	shName := "sh"
	cmdStr := "echo sse-chunk-1; sleep 0.5; echo sse-chunk-2"
	if runtime.GOOS == "windows" {
		shName = "cmd"
		cmdStr = "echo sse-chunk-1 & ping -n 2 127.0.0.1 >nul & echo sse-chunk-2"
	}

	// 1. Long shell_exec with wait_ms=220ms and _meta.progressToken emits SSE notifications/progress heartbeats
	//    matching Harmony Android McpProtocol.kt and returns structured still_running + session_id + cursor.
	prog1, res1 := postMCP(101, "tools/call", map[string]any{
		"name": "shell_exec",
		"arguments": map[string]any{
			"shell":       shName,
			"command":     cmdStr,
			"wait_ms":     220,
			"timeout_sec": 30,
		},
		"_meta": map[string]any{
			"progressToken": "android-hb-101",
		},
	})
	if len(prog1) < 3 {
		t.Fatalf("expected >= 3 SSE notifications/progress frames over Streamable HTTP, got %d (%+v)", len(prog1), prog1)
	}
	for i, p := range prog1 {
		if p.ProgressToken != "android-hb-101" {
			t.Fatalf("progress frame #%d token=%v want android-hb-101", i, p.ProgressToken)
		}
		if strings.TrimSpace(p.Message) == "" {
			t.Fatalf("progress frame #%d missing message: %+v", i, p)
		}
	}

	var toolRes1 struct {
		StructuredContent struct {
			StillRunning bool   `json:"still_running"`
			Status       string `json:"status"`
			SessionID    string `json:"session_id"`
			Cursor       int64  `json:"cursor"`
			Stdout       string `json:"stdout"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(res1, &toolRes1); err != nil {
		t.Fatalf("decode shell_exec result: %v (%s)", err, string(res1))
	}
	sc1 := toolRes1.StructuredContent
	if !sc1.StillRunning || sc1.Status != "still_running" || sc1.SessionID == "" {
		t.Fatalf("expected still_running + session_id in Streamable HTTP result, got %s", string(res1))
	}

	// 2. Continuation poll via shell_session_send over Streamable HTTP SSE with _meta.progressToken
	//    streams heartbeats while waiting and completes cleanly with exit_code=0.
	combined := sc1.Stdout
	cur := sc1.Cursor
	totalPollProgress := 0
	var done bool
	deadline := time.Now().Add(6 * time.Second)
	for reqID := 102; !done && time.Now().Before(deadline); reqID++ {
		progN, resN := postMCP(reqID, "tools/call", map[string]any{
			"name": "shell_session_send",
			"arguments": map[string]any{
				"session_id": sc1.SessionID,
				"cursor":     cur,
				"wait_ms":    200,
			},
			"_meta": map[string]any{
				"progressToken": "android-hb-poll",
			},
		})
		for _, p := range progN {
			if p.ProgressToken == "android-hb-poll" {
				totalPollProgress++
			}
		}
		var pollOut struct {
			StructuredContent struct {
				Output       string `json:"output"`
				Running      bool   `json:"running"`
				StillRunning bool   `json:"still_running"`
				Status       string `json:"status"`
				Cursor       int64  `json:"cursor"`
				ExitCode     *int   `json:"exit_code"`
			} `json:"structuredContent"`
		}
		if err := json.Unmarshal(resN, &pollOut); err != nil {
			t.Fatalf("decode poll result: %v (%s)", err, string(resN))
		}
		combined += pollOut.StructuredContent.Output
		cur = pollOut.StructuredContent.Cursor
		if !pollOut.StructuredContent.Running {
			done = true
			if pollOut.StructuredContent.StillRunning || pollOut.StructuredContent.Status != "exited" {
				t.Fatalf("expected exited status at completion, got %s", string(resN))
			}
			if pollOut.StructuredContent.ExitCode == nil || *pollOut.StructuredContent.ExitCode != 0 {
				t.Fatalf("expected exit_code=0 at completion, got %s", string(resN))
			}
		}
	}
	if !done {
		t.Fatalf("Streamable HTTP cursor continuation never reached exited state; combined=%q", combined)
	}
	if totalPollProgress < 1 {
		t.Fatalf("expected >= 1 notifications/progress heartbeat during Streamable HTTP shell_session_send wait, got %d", totalPollProgress)
	}
	if !strings.Contains(combined, "sse-chunk-1") || !strings.Contains(combined, "sse-chunk-2") {
		t.Fatalf("expected lossless SSE continuation output with both chunks, got %q", combined)
	}
}

func TestLocalDashboardHasNoLegacyAtMeCopy(t *testing.T) {
	if !strings.Contains(localDashboardHTML, "scan in Harmony Android") {
		t.Fatalf("expected local dashboard QR caption to reference Harmony Android")
	}
	if strings.Contains(localDashboardHTML, "(@me)") {
		t.Fatalf("local dashboard HTML still contains stale (@me) reference")
	}
}
