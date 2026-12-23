package gui

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

type mockGUIPlatform struct {
	mu              sync.Mutex
	frame           *image.RGBA
	elements        []platform.UIElement
	clicks          []platform.MouseActionRequest
	lastOpts        platform.ScreenCaptureOptions
	lastInspectOpts platform.UIInspectOptions
}

func newMockGUIPlatform() *mockGUIPlatform {
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := 0; y < 1080; y++ {
		for x := 0; x < 1920; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 255) / 1920),
				G: uint8((y * 255) / 1080),
				B: uint8(((x + y) / 4) & 0xFF),
				A: 255,
			})
		}
	}
	return &mockGUIPlatform{
		frame: img,
		elements: []platform.UIElement{
			{Name: "Run Tests", ControlType: "Button", AutomationID: "btnRun", X: 200, Y: 100, Width: 160, Height: 48, CenterX: 280, CenterY: 124, Enabled: true},
			{Name: "Search", ControlType: "Edit", AutomationID: "txtSearch", X: 600, Y: 100, Width: 300, Height: 40, CenterX: 750, CenterY: 120, Enabled: true},
		},
	}
}

func (m *mockGUIPlatform) InitDPI() error { return nil }
func (m *mockGUIPlatform) SystemInfo(context.Context) (*platform.SystemInfo, error) {
	return &platform.SystemInfo{}, nil
}
func (m *mockGUIPlatform) ClipboardGet(context.Context) (string, error) { return "", nil }
func (m *mockGUIPlatform) ClipboardSet(context.Context, string) error   { return nil }
func (m *mockGUIPlatform) ListProcesses(context.Context, string) ([]platform.ProcessInfo, error) {
	return nil, nil
}
func (m *mockGUIPlatform) KillProcess(context.Context, uint32, bool) error { return nil }
func (m *mockGUIPlatform) ListDisplays(context.Context) ([]platform.DisplayInfo, error) {
	return []platform.DisplayInfo{{Index: 0, Primary: true, X: 0, Y: 0, Width: 1920, Height: 1080, ScaleFactor: 1}}, nil
}
func (m *mockGUIPlatform) CaptureScreen(_ context.Context, opts platform.ScreenCaptureOptions) (*platform.ScreenCaptureResult, error) {
	m.mu.Lock()
	m.lastOpts = opts
	src := m.frame
	m.mu.Unlock()

	originX, originY := 0, 0
	if opts.RegionW > 0 && opts.RegionH > 0 {
		originX, originY = opts.RegionX, opts.RegionY
		sub := image.NewRGBA(image.Rect(0, 0, opts.RegionW, opts.RegionH))
		for y := 0; y < opts.RegionH; y++ {
			for x := 0; x < opts.RegionW; x++ {
				sx := min(max(originX+x, 0), src.Bounds().Dx()-1)
				sy := min(max(originY+y, 0), src.Bounds().Dy()-1)
				sub.SetRGBA(x, y, src.RGBAAt(sx, sy))
			}
		}
		src = sub
	}
	return platform.ProcessCapturedFrame(src, originX, originY, opts)
}
func (m *mockGUIPlatform) SetSmoothMouse(bool) {}
func (m *mockGUIPlatform) MouseAction(_ context.Context, req platform.MouseActionRequest) error {
	m.mu.Lock()
	m.clicks = append(m.clicks, req)
	m.mu.Unlock()
	return nil
}
func (m *mockGUIPlatform) KeyboardAction(context.Context, platform.KeyboardActionRequest) error {
	return nil
}
func (m *mockGUIPlatform) ListWindows(context.Context, string) ([]platform.WindowInfo, error) {
	return nil, nil
}
func (m *mockGUIPlatform) ManageWindow(context.Context, platform.WindowManageRequest) (*platform.WindowInfo, error) {
	return nil, nil
}
func (m *mockGUIPlatform) LaunchApp(context.Context, string, string, string) error { return nil }
func (m *mockGUIPlatform) InspectUI(_ context.Context, opts platform.UIInspectOptions) ([]platform.UIElement, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastInspectOpts = opts
	return append([]platform.UIElement(nil), m.elements...), "Mock IDE", nil
}
func (m *mockGUIPlatform) Notify(context.Context, string, string) error    { return nil }
func (m *mockGUIPlatform) MediaControl(context.Context, string, int) error { return nil }
func (m *mockGUIPlatform) RecyclePath(context.Context, string) error       { return nil }
func (m *mockGUIPlatform) PowerAction(context.Context, string, int) error  { return nil }
func (m *mockGUIPlatform) Close() error                                    { return nil }

func TestMobileVLMPerceptionSoMDedupZoomCompactAndProgress(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	defer pol.Close()

	mockPlat := newMockGUIPlatform()
	srv := mcp.NewServer(&mcp.Implementation{Name: "test-gui", Version: "1.0.0"}, nil)

	var activityLabels []string
	Register(srv, tools.Dependencies{
		Policy:    pol,
		Platform:  mockPlat,
		Transport: "http",
		Registry:  tools.NewRegistry(),
		OnActivity: func(_, label string) {
			activityLabels = append(activityLabels, label)
		},
	})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}

	var progMu sync.Mutex
	var progressEvents []*mcp.ProgressNotificationParams
	client := mcp.NewClient(&mcp.Implementation{Name: "harmony-test", Version: "1.0.0"}, &mcp.ClientOptions{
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

	// 1. screen_capture with target_tokens=112 + som=true + compact=true
	capRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "screen_capture",
		Arguments: map[string]any{
			"target_tokens": 112,
			"som":           true,
			"compact":       true,
		},
	})
	if err != nil || capRes.IsError {
		t.Fatalf("screen_capture(som=true) failed: err=%v res=%+v", err, capRes)
	}
	if len(capRes.Content) != 2 {
		t.Fatalf("expected ImageContent + compact legend TextContent, got %d", len(capRes.Content))
	}
	legend := capRes.Content[1].(*mcp.TextContent).Text
	if !strings.Contains(legend, "448x256 (112 vtok)") || !strings.Contains(legend, `[1] Button "Run Tests"`) || !strings.Contains(legend, `[2] Edit "Search"`) {
		t.Fatalf("unexpected compact SoM legend: %s", legend)
	}

	// 2. skip_if_unchanged=true returns {unchanged: true} with ZERO image bytes!
	dedupRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "screen_capture",
		Arguments: map[string]any{
			"target_tokens":     112,
			"som":               true,
			"skip_if_unchanged": true,
		},
	})
	if err != nil || dedupRes.IsError {
		t.Fatalf("screen_capture(skip_if_unchanged) failed: err=%v", err)
	}
	if len(dedupRes.Content) != 1 {
		t.Fatalf("expected 1 text-only item (0 images) on unchanged frame, got %d", len(dedupRes.Content))
	}
	for _, c := range dedupRes.Content {
		if _, isImg := c.(*mcp.ImageContent); isImg {
			t.Fatalf("expected 0 ImageContent on unchanged frame")
		}
	}
	var dedupMeta map[string]any
	_ = json.Unmarshal([]byte(dedupRes.Content[0].(*mcp.TextContent).Text), &dedupMeta)
	if unchanged, _ := dedupMeta["unchanged"].(bool); !unchanged {
		t.Fatalf("expected unchanged=true, got %+v", dedupMeta)
	}

	// 3. zoom_som_id=1 performs 1:1 native-resolution crop around element #1!
	zoomRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "screen_capture",
		Arguments: map[string]any{
			"zoom_som_id": 1,
			"zoom_pad":    20,
		},
	})
	if err != nil || zoomRes.IsError {
		t.Fatalf("screen_capture(zoom_som_id=1) failed: err=%v res=%+v", err, zoomRes)
	}
	var zoomMeta platform.ScreenCaptureResult
	_ = json.Unmarshal([]byte(zoomRes.Content[1].(*mcp.TextContent).Text), &zoomMeta)
	// Element #1 is 160x48 at (200,100) + 20px pad on each side -> 200x88 at (180,80), 1:1 scale!
	if zoomMeta.OriginX != 180 || zoomMeta.OriginY != 80 || zoomMeta.ImageWidth != 200 || zoomMeta.ImageHeight != 88 || zoomMeta.ScaleX != 1 || zoomMeta.ScaleY != 1 {
		t.Fatalf("unexpected 1:1 zoom_som_id crop: %+v", zoomMeta)
	}

	// 4. ui_click(som_id=1) resolves cached SoM element #1 and clicks exact center (280,124)!
	clickRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ui_click",
		Arguments: map[string]any{"som_id": 1},
	})
	if err != nil || clickRes.IsError {
		t.Fatalf("ui_click(som_id=1) failed: err=%v res=%+v", err, clickRes)
	}

	// 5. gui_batch with som_click + progressToken emits live notifications/progress!
	batchParams := &mcp.CallToolParams{
		Name: "gui_batch",
		Arguments: map[string]any{
			"step_delay_ms": 1,
			"actions": []map[string]any{
				{"type": "som_click", "som_id": 2},
				{"type": "type_text", "text": "harmony"},
			},
		},
	}
	batchParams.SetProgressToken("tok-gui-1")
	gbRes, err := sess.CallTool(ctx, batchParams)
	if err != nil || gbRes.IsError {
		t.Fatalf("gui_batch(som_click) failed: err=%v res=%+v", err, gbRes)
	}

	mockPlat.mu.Lock()
	clicks := append([]platform.MouseActionRequest(nil), mockPlat.clicks...)
	mockPlat.mu.Unlock()
	if len(clicks) != 2 || clicks[0].X != 280 || clicks[0].Y != 124 || clicks[1].X != 750 || clicks[1].Y != 120 {
		t.Fatalf("unexpected SoM clicks: %+v", clicks)
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	pCount := 0
	for {
		progMu.Lock()
		pCount = len(progressEvents)
		progMu.Unlock()
		if pCount >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pCount < 2 {
		t.Fatalf("expected >= 2 progress notifications from gui_batch, got %d", pCount)
	}

	// Dynamic default client name should be Harmony (never hardcoded Gemini).
	for _, lbl := range activityLabels {
		if strings.Contains(lbl, "Gemini") {
			t.Fatalf("expected dynamic client name (Harmony), got hardcoded Gemini label: %q", lbl)
		}
	}

	// 6. ui_inspect(format="compact") returns compact text with NO duplicated StructuredContent!
	uiRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "ui_inspect",
		Arguments: map[string]any{
			"format":            "compact",
			"exclude_processes": []string{"1Password.exe", "keepassxc"},
		},
	})
	if err != nil || uiRes.IsError {
		t.Fatalf("ui_inspect(compact) failed: err=%v res=%+v", err, uiRes)
	}
	mockPlat.mu.Lock()
	gotExclude := append([]string(nil), mockPlat.lastInspectOpts.ExcludeProcesses...)
	mockPlat.mu.Unlock()
	if len(gotExclude) != 2 || gotExclude[0] != "1Password.exe" || gotExclude[1] != "keepassxc" {
		t.Fatalf("expected exclude_processes forwarded to InspectUI, got %v", gotExclude)
	}
	if uiRes.StructuredContent != nil {
		t.Fatalf("expected nil StructuredContent in compact ui_inspect mode to avoid token duplication")
	}
	compactText := uiRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(compactText, `window="Mock IDE" count=2`) || !strings.Contains(compactText, `#1 Button "Run Tests" (id=btnRun) [280,124 160x48]`) {
		t.Fatalf("unexpected compact ui_inspect output:\n%s", compactText)
	}
}

func TestGUIScreenCaptureRegionBoundsSoMCacheAndUTF8Labels(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Policy.AuditLogPath = ""
	pol, _ := policy.New(cfg.Policy)
	defer pol.Close()

	mockPlat := newMockGUIPlatform()
	mockPlat.elements = []platform.UIElement{
		{Name: strings.Repeat("إعدادات_النظام_", 10), ControlType: "Button", X: 100, Y: 100, Width: 120, Height: 40, CenterX: 160, CenterY: 120, Enabled: true},
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "test-gui-sec", Version: "1.0.0"}, nil)
	Register(srv, tools.Dependencies{Policy: pol, Platform: mockPlat, Transport: "http", Registry: tools.NewRegistry()})

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	_, _ = srv.Connect(ctx, st, nil)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1.0.0"}, nil)
	sess, _ := client.Connect(ctx, ct, nil)
	defer sess.Close()

	// 1. Unbounded region_w / region_h must be rejected to prevent heap OOM!
	oomRes, oomErr := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "screen_capture",
		Arguments: map[string]any{"region_w": 100000, "region_h": 100000},
	})
	if oomErr == nil && (oomRes == nil || !oomRes.IsError) {
		t.Fatalf("expected 100000x100000 capture region rejected")
	}

	// 2. Call 1: screen_capture(som=false), Call 2: screen_capture(som=true, skip_if_unchanged=true)
	//    must NOT return unchanged with a missing SoM snapshot; it must draw & cache SoM so ui_click(som_id=1) works!
	r1, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "screen_capture",
		Arguments: map[string]any{"som": false, "target_tokens": 112},
	})
	if err != nil || r1.IsError {
		t.Fatalf("capture som=false failed: err=%v res=%+v", err, r1)
	}
	r2, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "screen_capture",
		Arguments: map[string]any{"som": true, "skip_if_unchanged": true, "target_tokens": 112, "compact": true},
	})
	if err != nil || r2.IsError {
		t.Fatalf("capture som=true skip_if_unchanged failed: err=%v res=%+v", err, r2)
	}
	if len(r2.Content) != 2 {
		t.Fatalf("expected full SoM capture (image + legend) when prior capture had som=false, got %d content items", len(r2.Content))
	}
	legend := r2.Content[1].(*mcp.TextContent).Text
	if !utf8.ValidString(legend) {
		t.Fatalf("formatCompactCaptureLegend produced invalid UTF-8: %q", legend)
	}
	if clickRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ui_click",
		Arguments: map[string]any{"som_id": 1},
	}); err != nil || clickRes.IsError {
		t.Fatalf("ui_click(som_id=1) failed after som=false -> som=true capture: err=%v res=%+v", err, clickRes)
	}

	// 3. Compact UI inspect truncates Arabic labels without invalid UTF-8.
	uiRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ui_inspect",
		Arguments: map[string]any{"format": "compact"},
	})
	if err != nil || uiRes.IsError {
		t.Fatalf("ui_inspect failed: err=%v res=%+v", err, uiRes)
	}
	if !utf8.ValidString(uiRes.Content[0].(*mcp.TextContent).Text) {
		t.Fatalf("formatCompactUIElements produced invalid UTF-8")
	}
}
