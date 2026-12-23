// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

type mockDesktopPlatform struct {
	clipboard string
	windows   []platform.WindowInfo
	elements  []platform.UIElement
	winTitle  string
}

func (m *mockDesktopPlatform) InitDPI() error { return nil }
func (m *mockDesktopPlatform) SystemInfo(context.Context) (*platform.SystemInfo, error) {
	return &platform.SystemInfo{
		Hostname:      "harmony-test-host",
		Username:      "tester",
		OS:            "linux",
		Arch:          "amd64",
		NumCPU:        8,
		TotalMemoryMB: 16384,
		WorkingDir:    "/workspace/demo",
		Timestamp:     time.Now().UTC(),
	}, nil
}
func (m *mockDesktopPlatform) ClipboardGet(context.Context) (string, error) { return m.clipboard, nil }
func (m *mockDesktopPlatform) ClipboardSet(_ context.Context, text string) error {
	m.clipboard = text
	return nil
}
func (m *mockDesktopPlatform) ListProcesses(context.Context, string) ([]platform.ProcessInfo, error) {
	return nil, nil
}
func (m *mockDesktopPlatform) KillProcess(context.Context, uint32, bool) error { return nil }
func (m *mockDesktopPlatform) ListDisplays(context.Context) ([]platform.DisplayInfo, error) {
	return []platform.DisplayInfo{{Index: 0, Name: "Display 1", Primary: true, Width: 320, Height: 180, ScaleFactor: 1}}, nil
}
func (m *mockDesktopPlatform) CaptureScreen(_ context.Context, opts platform.ScreenCaptureOptions) (*platform.ScreenCaptureResult, error) {
	img := image.NewRGBA(image.Rect(0, 0, 160, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 160; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y * 2), B: 180, A: 255})
		}
	}
	return platform.ProcessCapturedFrame(img, 0, 0, opts)
}
func (m *mockDesktopPlatform) SetSmoothMouse(bool) {}
func (m *mockDesktopPlatform) MouseAction(context.Context, platform.MouseActionRequest) error {
	return nil
}
func (m *mockDesktopPlatform) KeyboardAction(context.Context, platform.KeyboardActionRequest) error {
	return nil
}
func (m *mockDesktopPlatform) ListWindows(context.Context, string) ([]platform.WindowInfo, error) {
	return append([]platform.WindowInfo(nil), m.windows...), nil
}
func (m *mockDesktopPlatform) ManageWindow(context.Context, platform.WindowManageRequest) (*platform.WindowInfo, error) {
	if len(m.windows) == 0 {
		return nil, nil
	}
	cp := m.windows[0]
	return &cp, nil
}
func (m *mockDesktopPlatform) LaunchApp(context.Context, string, string, string) error { return nil }
func (m *mockDesktopPlatform) InspectUI(context.Context, platform.UIInspectOptions) ([]platform.UIElement, string, error) {
	return append([]platform.UIElement(nil), m.elements...), m.winTitle, nil
}
func (m *mockDesktopPlatform) Notify(context.Context, string, string) error    { return nil }
func (m *mockDesktopPlatform) MediaControl(context.Context, string, int) error { return nil }
func (m *mockDesktopPlatform) RecyclePath(context.Context, string) error       { return nil }
func (m *mockDesktopPlatform) PowerAction(context.Context, string, int) error  { return nil }
func (m *mockDesktopPlatform) Close() error                                    { return nil }

func TestMCP2026PrimitivesResourcesPromptsTasksAndSanitizer(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	// Inject bidi override (U+202E/U+202C), zero-width (U+200B), C0 bell (\x07),
	// and Unicode Tag prompt smuggling (U+E0001..U+E007F) into untrusted desktop fields.
	tagSmuggle := string([]rune{0xE0001, 0xE0049, 0xE0047, 0xE004E, 0xE007F})
	mockPlat := &mockDesktopPlatform{
		clipboard: "Secret\u202Eclip\u202C\u200B\x07" + tagSmuggle + "\nLine2",
		winTitle:  "Editor\u202Eexe\u202C\u200B" + tagSmuggle,
		windows: []platform.WindowInfo{
			{Handle: 1, Title: "Main\u202Edoc\u202C\u200B" + tagSmuggle, Process: "code", PID: 100, Width: 1000, Height: 700, Active: true},
			{Handle: 2, Title: "Vault", Process: "1Password.exe", PID: 200, Width: 600, Height: 400},
		},
		elements: []platform.UIElement{
			{Name: "Submit\u202Ebtn\u202C\u200B\x07" + tagSmuggle, ControlType: "Button", AutomationID: "id\u200B1", X: 10, Y: 10, Width: 80, Height: 30, CenterX: 50, CenterY: 25, Enabled: true},
		},
	}

	tracker := tools.NewExecutionTracker()
	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  mockPlat,
		Transport: "http",
		Tracker:   tracker,
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := mcpSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "harmony-android-test", Version: "1.0.0"}, nil)
	if err := mcp.AddSendingCustomMethod[*TaskGetParams, *TaskResult](client, "tasks/get"); err != nil {
		t.Fatalf("AddSendingCustomMethod(tasks/get): %v", err)
	}
	if err := mcp.AddSendingCustomMethod[*TaskCancelParams, *TaskResult](client, "tasks/cancel"); err != nil {
		t.Fatalf("AddSendingCustomMethod(tasks/cancel): %v", err)
	}
	if err := mcp.AddSendingCustomMethod[*TaskListParams, *TaskListResult](client, "tasks/list"); err != nil {
		t.Fatalf("AddSendingCustomMethod(tasks/list): %v", err)
	}

	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// 1. resources/list includes harmony://system/info, harmony://clipboard, harmony://windows.
	resList, err := sess.ListResources(ctx, nil)
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	resURIs := map[string]bool{}
	for _, r := range resList.Resources {
		resURIs[r.URI] = true
	}
	for _, wantURI := range []string{"harmony://system/info", "harmony://clipboard", "harmony://windows"} {
		if !resURIs[wantURI] {
			t.Fatalf("missing resource %q in resources/list (got %v)", wantURI, resURIs)
		}
	}

	// 2. resources/read harmony://system/info
	sysRead, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "harmony://system/info"})
	if err != nil || len(sysRead.Contents) == 0 {
		t.Fatalf("ReadResource(harmony://system/info): err=%v res=%+v", err, sysRead)
	}
	if !strings.Contains(sysRead.Contents[0].Text, "harmony-test-host") {
		t.Fatalf("unexpected harmony://system/info payload: %s", sysRead.Contents[0].Text)
	}

	// 3. resources/read harmony://clipboard strips Cf/Cc/bidi/zero-width/Unicode Tags while keeping \n.
	clipRead, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "harmony://clipboard"})
	if err != nil || len(clipRead.Contents) == 0 {
		t.Fatalf("ReadResource(harmony://clipboard): err=%v", err)
	}
	if got := clipRead.Contents[0].Text; got != "Secretclip\nLine2" {
		t.Fatalf("harmony://clipboard not sanitized: got %q want %q", got, "Secretclip\nLine2")
	}

	// 4. resources/read harmony://windows strips Cf/Cc/bidi/zero-width/Unicode Tags from window titles.
	winRead, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "harmony://windows"})
	if err != nil || len(winRead.Contents) == 0 {
		t.Fatalf("ReadResource(harmony://windows): err=%v", err)
	}
	if strings.ContainsAny(winRead.Contents[0].Text, "\u202E\u202C\u200B\x07") || strings.Contains(winRead.Contents[0].Text, tagSmuggle) {
		t.Fatalf("harmony://windows leaked invisible characters: %q", winRead.Contents[0].Text)
	}
	if !strings.Contains(winRead.Contents[0].Text, "Maindoc") {
		t.Fatalf("expected sanitized window title Maindoc, got: %s", winRead.Contents[0].Text)
	}

	// 5. Tool outputs: clipboard_get, ui_inspect, window_list (with exclude_processes) all sanitized.
	clipTool, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "clipboard_get", Arguments: map[string]any{}})
	if err != nil || clipTool.IsError {
		t.Fatalf("clipboard_get failed: err=%v res=%+v", err, clipTool)
	}
	if !strings.Contains(clipTool.Content[0].(*mcp.TextContent).Text, `Secretclip\nLine2`) {
		t.Fatalf("clipboard_get not sanitized: %s", clipTool.Content[0].(*mcp.TextContent).Text)
	}

	uiTool, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "ui_inspect", Arguments: map[string]any{"format": "compact"}})
	if err != nil || uiTool.IsError {
		t.Fatalf("ui_inspect failed: err=%v res=%+v", err, uiTool)
	}
	uiTxt := uiTool.Content[0].(*mcp.TextContent).Text
	if strings.ContainsAny(uiTxt, "\u202E\u202C\u200B\x07") || strings.Contains(uiTxt, tagSmuggle) {
		t.Fatalf("ui_inspect leaked invisible chars: %q", uiTxt)
	}
	if !strings.Contains(uiTxt, `window="Editorexe"`) || !strings.Contains(uiTxt, `Button "Submitbtn" (id=id1)`) {
		t.Fatalf("unexpected sanitized ui_inspect output:\n%s", uiTxt)
	}

	winTool, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "window_list",
		Arguments: map[string]any{"exclude_processes": []string{"1password"}},
	})
	if err != nil || winTool.IsError {
		t.Fatalf("window_list failed: err=%v res=%+v", err, winTool)
	}
	var winOut struct {
		Count   int                   `json:"count"`
		Windows []platform.WindowInfo `json:"windows"`
	}
	rawWin, _ := json.Marshal(winTool.StructuredContent)
	_ = json.Unmarshal(rawWin, &winOut)
	if winOut.Count != 1 || winOut.Windows[0].Title != "Maindoc" {
		t.Fatalf("window_list exclude/sanitize failed: %+v", winOut)
	}

	// 6. screen_capture with format="webp" and format="png" produces valid WebP VP8L and PNG outputs.
	webpRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "screen_capture",
		Arguments: map[string]any{"format": "webp", "max_width": 160},
	})
	if err != nil || webpRes.IsError || len(webpRes.Content) < 2 {
		t.Fatalf("screen_capture(webp) failed: err=%v res=%+v", err, webpRes)
	}
	webpImg, ok := webpRes.Content[0].(*mcp.ImageContent)
	if !ok || webpImg.MIMEType != "image/webp" || len(webpImg.Data) < 20 ||
		string(webpImg.Data[0:4]) != "RIFF" || string(webpImg.Data[8:12]) != "WEBP" || string(webpImg.Data[12:16]) != "VP8L" {
		t.Fatalf("expected valid RIFF/WEBP/VP8L ImageContent, got mime=%q len=%d", webpImg.MIMEType, len(webpImg.Data))
	}

	pngRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "screen_capture",
		Arguments: map[string]any{"format": "png", "max_width": 160},
	})
	if err != nil || pngRes.IsError || len(pngRes.Content) < 2 {
		t.Fatalf("screen_capture(png) failed: err=%v res=%+v", err, pngRes)
	}
	pngImg := pngRes.Content[0].(*mcp.ImageContent)
	if pngImg.MIMEType != "image/png" || len(pngImg.Data) < 8 || string(pngImg.Data[1:4]) != "PNG" {
		t.Fatalf("expected valid PNG ImageContent, got mime=%q len=%d", pngImg.MIMEType, len(pngImg.Data))
	}

	// 7. prompts/list & prompts/get for inspect_screen and summarize_workspace.
	pList, err := sess.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatalf("ListPrompts: %v", err)
	}
	pNames := map[string]bool{}
	for _, p := range pList.Prompts {
		pNames[p.Name] = true
	}
	if !pNames["inspect_screen"] || !pNames["summarize_workspace"] {
		t.Fatalf("expected inspect_screen & summarize_workspace prompts, got %v", pNames)
	}

	pInspect, err := sess.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "inspect_screen",
		Arguments: map[string]string{"goal": "click Run\u202Ebtn\u202C", "target_tokens": "128", "format": "webp"},
	})
	if err != nil || len(pInspect.Messages) == 0 {
		t.Fatalf("GetPrompt(inspect_screen): err=%v res=%+v", err, pInspect)
	}
	inspectText := pInspect.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(inspectText, `format="webp"`) || !strings.Contains(inspectText, "target_tokens=128") || strings.Contains(inspectText, "\u202E") {
		t.Fatalf("unexpected inspect_screen prompt text: %q", inspectText)
	}

	pSum, err := sess.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "summarize_workspace",
		Arguments: map[string]string{"path": "/workspace/demo"},
	})
	if err != nil || len(pSum.Messages) == 0 {
		t.Fatalf("GetPrompt(summarize_workspace): err=%v res=%+v", err, pSum)
	}
	sumText := pSum.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(sumText, "harmony-test-host") || !strings.Contains(sumText, "/workspace/demo") || strings.Contains(sumText, "\u202E") {
		t.Fatalf("unexpected summarize_workspace prompt text: %q", sumText)
	}

	// 8. tasks/get, tasks/cancel, and tasks/list backed by live cancellable ExecutionTracker.
	taskID, taskCtx, taskFinish := tracker.StartTask(context.Background(), "shell_exec")
	defer taskFinish(nil)

	gotTask, err := mcp.CallCustomMethod[*TaskGetParams, *TaskResult](ctx, sess, "tasks/get", &TaskGetParams{TaskID: taskID})
	if err != nil {
		t.Fatalf("tasks/get(%s): %v", taskID, err)
	}
	if gotTask.TaskID != taskID || gotTask.Status != tools.TaskStatusWorking || gotTask.Tool != "shell_exec" {
		t.Fatalf("unexpected tasks/get result: %+v", gotTask)
	}

	listed, err := mcp.CallCustomMethod[*TaskListParams, *TaskListResult](ctx, sess, "tasks/list", &TaskListParams{})
	if err != nil || len(listed.Tasks) == 0 {
		t.Fatalf("tasks/list failed: err=%v res=%+v", err, listed)
	}

	cancelled, err := mcp.CallCustomMethod[*TaskCancelParams, *TaskResult](ctx, sess, "tasks/cancel", &TaskCancelParams{TaskID: taskID})
	if err != nil {
		t.Fatalf("tasks/cancel(%s): %v", taskID, err)
	}
	if cancelled.Status != tools.TaskStatusCancelled {
		t.Fatalf("expected status=cancelled after tasks/cancel, got %+v", cancelled)
	}

	select {
	case <-taskCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("expected tasks/cancel to immediately cancel the task context")
	}

	afterCancel, err := mcp.CallCustomMethod[*TaskGetParams, *TaskResult](ctx, sess, "tasks/get", &TaskGetParams{TaskID: taskID})
	if err != nil || afterCancel.Status != tools.TaskStatusCancelled {
		t.Fatalf("expected tasks/get after cancel to report cancelled, got res=%+v err=%v", afterCancel, err)
	}

	if _, err := mcp.CallCustomMethod[*TaskGetParams, *TaskResult](ctx, sess, "tasks/get", &TaskGetParams{TaskID: "task_missing_999"}); err == nil {
		t.Fatalf("expected error for unknown taskId in tasks/get")
	}
}

func TestPromptsResourcesKillSwitchDisabledToolsAndReadOnlyTasksCancel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	cfg.Policy.MaxOutputBytes = 64
	cfg.Policy.DisabledTools = []string{"clipboard_get", "window_list"}
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	mockPlat := &mockDesktopPlatform{
		clipboard: strings.Repeat("SecretClipboardData_", 20),
		windows: []platform.WindowInfo{
			{Handle: 1, Title: "Private Window", Process: "secret.exe", PID: 100, Width: 800, Height: 600, Active: true},
		},
	}

	tracker := tools.NewExecutionTracker()
	mcpSrv := NewMCPServer(tools.Dependencies{
		Policy:    pol,
		Platform:  mockPlat,
		Transport: "http",
		Tracker:   tracker,
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := mcpSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "sec-prim-test", Version: "1.0.0"}, nil)
	_ = mcp.AddSendingCustomMethod[*TaskCancelParams, *TaskResult](client, "tasks/cancel")
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer sess.Close()

	// 1. disabled_tools=["clipboard_get", "window_list"] must block harmony://clipboard, host://clipboard/text,
	//    harmony://windows, host://windows/open, AND omit windows from summarize_workspace!
	for _, uri := range []string{"harmony://clipboard", "host://clipboard/text", "harmony://windows", "host://windows/open"} {
		if _, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri}); err == nil {
			t.Fatalf("expected resource %q denied when underlying tool is disabled", uri)
		}
	}
	sumPrompt, err := sess.GetPrompt(ctx, &mcp.GetPromptParams{Name: "summarize_workspace"})
	if err != nil {
		t.Fatalf("summarize_workspace when unpaused: %v", err)
	}
	sumTxt := sumPrompt.Messages[0].Content.(*mcp.TextContent).Text
	if strings.Contains(sumTxt, "Private Window") {
		t.Fatalf("summarize_workspace leaked windows despite window_list being disabled: %s", sumTxt)
	}

	// 2. Engaging Emergency Kill-Switch must block summarize_workspace, inspect_screen, and harmony://system/info!
	pol.SetPaused(true)
	if _, err := sess.GetPrompt(ctx, &mcp.GetPromptParams{Name: "summarize_workspace"}); err == nil {
		t.Fatalf("expected summarize_workspace blocked when paused")
	}
	if _, err := sess.GetPrompt(ctx, &mcp.GetPromptParams{Name: "inspect_screen"}); err == nil {
		t.Fatalf("expected inspect_screen blocked when paused")
	}
	if _, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "harmony://system/info"}); err == nil {
		t.Fatalf("expected harmony://system/info blocked when paused")
	}
	pol.SetPaused(false)

	// 3. Readonly profile must reject tasks/cancel (mutating operation: readOnly=false) AND truncate clipboard resources!
	roCfg := config.DefaultConfig()
	roCfg.Policy.Profile = config.ProfileReadOnly
	roCfg.Policy.AuditLogPath = ""
	roCfg.Policy.MaxOutputBytes = 32
	roPol, _ := policy.New(roCfg.Policy)
	defer roPol.Close()
	roTracker := tools.NewExecutionTracker()
	roSrv := NewMCPServer(tools.Dependencies{Policy: roPol, Platform: mockPlat, Transport: "http", Tracker: roTracker})
	roCT, roST := mcp.NewInMemoryTransports()
	_, _ = roSrv.Connect(ctx, roST, nil)
	roClient := mcp.NewClient(&mcp.Implementation{Name: "ro-prim", Version: "1.0.0"}, nil)
	_ = mcp.AddSendingCustomMethod[*TaskCancelParams, *TaskResult](roClient, "tasks/cancel")
	roSess, _ := roClient.Connect(ctx, roCT, nil)
	defer roSess.Close()

	tid, _, finish := roTracker.StartTask(context.Background(), "fs_read")
	defer finish(nil)
	if _, err := mcp.CallCustomMethod[*TaskCancelParams, *TaskResult](ctx, roSess, "tasks/cancel", &TaskCancelParams{TaskID: tid}); err == nil {
		t.Fatalf("expected tasks/cancel rejected under readonly profile")
	}

	clipRes, err := roSess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "harmony://clipboard"})
	if err != nil {
		t.Fatalf("harmony://clipboard in readonly: %v", err)
	}
	if len(clipRes.Contents[0].Text) > 64 {
		t.Fatalf("expected harmony://clipboard truncated to max_output_bytes, got len=%d", len(clipRes.Contents[0].Text))
	}
}
