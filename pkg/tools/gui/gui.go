package gui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/sanitize"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func sanitizeUIElement(el platform.UIElement) platform.UIElement {
	el.Name = sanitize.Label(el.Name)
	el.AutomationID = sanitize.Label(el.AutomationID)
	el.ControlType = sanitize.Label(el.ControlType)
	return el
}

func sanitizeUIElements(elems []platform.UIElement) []platform.UIElement {
	if len(elems) == 0 {
		return elems
	}
	out := make([]platform.UIElement, len(elems))
	for i, el := range elems {
		out[i] = sanitizeUIElement(el)
	}
	return out
}

type somSnapshot struct {
	ID           string
	OriginX      int
	OriginY      int
	SourceWidth  int
	SourceHeight int
	Elements     map[int]platform.UIElement
}

type targetHashEntry struct {
	Hash       string
	SnapshotID string
}

type captureState struct {
	mu           sync.RWMutex
	last         *platform.ScreenCaptureResult
	lastHashes   map[string]targetHashEntry
	snapshots    map[string]*somSnapshot
	snapOrder    []string
	latestSnapID string
}

func newCaptureState() *captureState {
	return &captureState{
		lastHashes: make(map[string]targetHashEntry),
		snapshots:  make(map[string]*somSnapshot),
	}
}

func (c *captureState) prevHash(targetKey string, requireSoMSnapshot bool) (hash, snapID string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if e, ok := c.lastHashes[targetKey]; ok {
		if requireSoMSnapshot {
			if _, hasSnap := c.snapshots[e.SnapshotID]; !hasSnap {
				return "", ""
			}
		}
		return e.Hash, e.SnapshotID
	}
	return "", ""
}

func captureTargetKey(displayIdx int, winHandle uint64, regX, regY, regW, regH, zoomSoM int, quadrant string, som bool, maxW, targetTokens int, align32 bool, format string) string {
	return fmt.Sprintf("d=%d;w=%d;r=%d,%d,%d,%d;z=%d;q=%s;som=%t;mw=%d;tt=%d;a32=%t;fmt=%s",
		displayIdx, winHandle, regX, regY, regW, regH, zoomSoM,
		strings.ToLower(strings.TrimSpace(quadrant)),
		som, maxW, targetTokens, align32, strings.ToLower(strings.TrimSpace(format)))
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}

const (
	maxCaptureRegionDim    = 16384
	maxCaptureRegionPixels = 64 * 1024 * 1024
)

func (c *captureState) set(targetKey string, r *platform.ScreenCaptureResult) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := *r
	cp.JPEG = nil
	c.last = &cp

	snapID := r.SnapshotID
	if snapID == "" {
		var b [4]byte
		_, _ = rand.Read(b[:])
		snapID = "s_" + hex.EncodeToString(b[:])
		r.SnapshotID = snapID
		cp.SnapshotID = snapID
	}

	if targetKey != "" && r.FrameHash != "" {
		c.lastHashes[targetKey] = targetHashEntry{Hash: r.FrameHash, SnapshotID: snapID}
	}

	if len(r.SoM) > 0 {
		elems := make(map[int]platform.UIElement, len(r.SoM))
		for _, item := range r.SoM {
			elems[item.ID] = item.Element
		}
		c.snapshots[snapID] = &somSnapshot{
			ID:           snapID,
			OriginX:      r.OriginX,
			OriginY:      r.OriginY,
			SourceWidth:  r.SourceWidth,
			SourceHeight: r.SourceHeight,
			Elements:     elems,
		}
		c.snapOrder = append(c.snapOrder, snapID)
		c.latestSnapID = snapID
		for len(c.snapOrder) > 8 {
			evict := c.snapOrder[0]
			c.snapOrder = c.snapOrder[1:]
			delete(c.snapshots, evict)
		}
	}
	return snapID
}

func (c *captureState) resolveSoM(snapshotID string, somID int) (platform.UIElement, *somSnapshot, error) {
	if somID <= 0 {
		return platform.UIElement{}, nil, errors.New("som_id must be > 0")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	id := strings.TrimSpace(snapshotID)
	if id == "" {
		id = c.latestSnapID
	}
	snap, ok := c.snapshots[id]
	if !ok || snap == nil {
		return platform.UIElement{}, nil, errors.New("no Set-of-Mark snapshot available; call screen_capture with som=true first")
	}
	el, ok := snap.Elements[somID]
	if !ok {
		return platform.UIElement{}, nil, fmt.Errorf("som_id %d not found in snapshot %s (valid range 1..%d)", somID, snap.ID, len(snap.Elements))
	}
	return el, snap, nil
}

func (c *captureState) mapScreenshotCoord(x, y int) (int, int, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.last == nil {
		return 0, 0, errors.New("no previous screen_capture available for coord_space=screenshot; call screen_capture first or use coord_space=physical")
	}
	px := c.last.OriginX + int(math.Round(float64(x)*c.last.ScaleX))
	py := c.last.OriginY + int(math.Round(float64(y)*c.last.ScaleY))
	return px, py, nil
}

// Register adds all screen vision, mouse, keyboard, batch automation, and UI automation tools.
func Register(srv *mcp.Server, deps tools.Dependencies) {
	state := newCaptureState()
	registerScreenInfo(srv, deps)
	registerScreenCapture(srv, deps, state)
	registerMouseAction(srv, deps, state)
	registerKeyboardAction(srv, deps)
	registerGUIBatch(srv, deps, state)
	registerUIInspect(srv, deps)
	registerUIClick(srv, deps, state)
}

type emptyInput struct{}

type screenInfoOutput struct {
	Displays []platform.DisplayInfo `json:"displays"`
}

func registerScreenInfo(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "screen_info",
		Title:       "Get Screen & Monitor Info",
		Description: "List all connected monitors with their physical pixel bounds, DPI scale factor, and primary flag.",
		Annotations: &mcp.ToolAnnotations{
			Title:         "Get Screen & Monitor Info",
			ReadOnlyHint:  true,
			OpenWorldHint: tools.BoolPtr(false),
		},
	}, func(ctx context.Context, _ emptyInput) (screenInfoOutput, error) {
		displays, err := deps.Platform.ListDisplays(ctx)
		if err != nil {
			return screenInfoOutput{}, err
		}
		return screenInfoOutput{Displays: displays}, nil
	})
}

type screenCaptureInput struct {
	DisplayIndex    *int   `json:"display_index,omitempty" jsonschema:"Monitor index (0 = primary monitor default; -1 = full virtual desktop; -2 = active window monitor)"`
	WindowHandle    uint64 `json:"window_handle,omitempty" jsonschema:"Optional specific window handle (from window_list) to capture"`
	RegionX         int    `json:"region_x,omitempty" jsonschema:"Optional crop region X in physical pixels"`
	RegionY         int    `json:"region_y,omitempty" jsonschema:"Optional crop region Y in physical pixels"`
	RegionW         int    `json:"region_w,omitempty" jsonschema:"Optional crop region width in physical pixels"`
	RegionH         int    `json:"region_h,omitempty" jsonschema:"Optional crop region height in physical pixels"`
	MaxWidth        int    `json:"max_width,omitempty" jsonschema:"Max image width in pixels (default 1280, max 3840; e.g. 448 for mobile VLM)"`
	TargetTokens    int    `json:"target_tokens,omitempty" jsonschema:"Optional 32x32 visual-token budget (e.g. 64, 112, 128 -> 448x256 = 112 visual tokens)"`
	Align32         bool   `json:"align_32,omitempty" jsonschema:"Snap output width and height to multiples of 32px"`
	Quality         int    `json:"quality,omitempty" jsonschema:"JPEG quality 1-95 (default 75)"`
	Format          string `json:"format,omitempty" jsonschema:"Image format: jpeg (default), webp (pure-Go lossless VP8L with PNG fallback), or png"`
	SoM             bool   `json:"som,omitempty" jsonschema:"Draw post-downscale Set-of-Mark [1]..[N] badges onto the screenshot and cache som_id targets for ui_click/gui_batch"`
	Annotate        bool   `json:"annotate,omitempty" jsonschema:"Alias for som=true"`
	SoMMaxElements  int    `json:"som_max_elements,omitempty" jsonschema:"Maximum Set-of-Mark badges to draw when som=true (default 60, max 120)"`
	SkipIfUnchanged bool   `json:"skip_if_unchanged,omitempty" jsonschema:"Skip returning image bytes if 64-bit dHash matches previous frame within diff_threshold"`
	DiffThreshold   *int   `json:"diff_threshold,omitempty" jsonschema:"Max 64-bit dHash Hamming distance considered unchanged when skip_if_unchanged=true (default 0)"`
	ZoomSoMID       int    `json:"zoom_som_id,omitempty" jsonschema:"1:1 native-resolution crop around cached Set-of-Mark element #k for dense or Arabic OCR"`
	ZoomPad         int    `json:"zoom_pad,omitempty" jsonschema:"Padding pixels around zoom_som_id crop (default 48)"`
	SnapshotID      string `json:"snapshot_id,omitempty" jsonschema:"Optional Set-of-Mark snapshot ID for zoom_som_id"`
	Quadrant        string `json:"quadrant,omitempty" jsonschema:"Quick screen quadrant crop: tl, tr, bl, br, or center"`
	Compact         bool   `json:"compact,omitempty" jsonschema:"Return ultra-compact SoM text legend instead of full JSON metadata"`
}

func registerScreenCapture(srv *mcp.Server, deps tools.Dependencies, state *captureState) {
	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:  "screen_capture",
		Title: "Capture Screen Screenshot",
		Description: "Capture a screenshot (JPEG, pure-Go lossless WebP VP8L, or PNG) of a monitor, virtual desktop, window, quadrant, or 1:1 ROI crop (zoom_som_id). " +
			"Supports format=webp|png|jpeg, target_tokens (32px-aligned Q4V1 budget, e.g. 112 -> 448x256), post-downscale Set-of-Mark badges (som=true), " +
			"and 64-bit dHash frame dedup (skip_if_unchanged=true returning 0 image bytes when unchanged).",
		Annotations: &mcp.ToolAnnotations{
			Title:         "Capture Screen Screenshot",
			ReadOnlyHint:  true,
			OpenWorldHint: tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in screenCaptureInput) (*mcp.CallToolResult, error) {
		displayIdx := 0
		if in.DisplayIndex != nil {
			displayIdx = *in.DisplayIndex
		}

		regX, regY, regW, regH := in.RegionX, in.RegionY, in.RegionW, in.RegionH
		winHandle := in.WindowHandle
		maxWidth := in.MaxWidth
		targetTokens := in.TargetTokens

		// 1:1 native-res ROI zoom around a previously cached Set-of-Mark element.
		if in.ZoomSoMID > 0 {
			el, snap, err := state.resolveSoM(in.SnapshotID, in.ZoomSoMID)
			if err != nil {
				return nil, err
			}
			pad := in.ZoomPad
			if pad <= 0 {
				pad = 48
			}
			rx := el.X - pad
			ry := el.Y - pad
			rx2 := el.X + el.Width + pad
			ry2 := el.Y + el.Height + pad
			if snap.SourceWidth > 0 && snap.SourceHeight > 0 {
				if rx < snap.OriginX {
					rx = snap.OriginX
				}
				if ry < snap.OriginY {
					ry = snap.OriginY
				}
				if rx2 > snap.OriginX+snap.SourceWidth {
					rx2 = snap.OriginX + snap.SourceWidth
				}
				if ry2 > snap.OriginY+snap.SourceHeight {
					ry2 = snap.OriginY + snap.SourceHeight
				}
			}
			regX, regY = rx, ry
			regW, regH = max(32, rx2-rx), max(32, ry2-ry)
			winHandle = 0
			// Preserve native 1:1 pixel fidelity unless caller explicitly requested a tighter cap.
			if maxWidth <= 0 && targetTokens <= 0 {
				maxWidth = regW
			}
		} else if q := strings.ToLower(strings.TrimSpace(in.Quadrant)); q != "" && regW == 0 && regH == 0 {
			if displays, err := deps.Platform.ListDisplays(ctx); err == nil && len(displays) > 0 {
				d := displays[0]
				if displayIdx >= 0 && displayIdx < len(displays) {
					d = displays[displayIdx]
				}
				regX, regY, regW, regH = computeQuadrantRect(d.X, d.Y, d.Width, d.Height, q)
			}
		}

		if regW < 0 || regH < 0 {
			return nil, errors.New("region_w and region_h must be >= 0")
		}
		if regW > maxCaptureRegionDim || regH > maxCaptureRegionDim || int64(regW)*int64(regH) > maxCaptureRegionPixels {
			return nil, fmt.Errorf("requested capture region %dx%d exceeds maximum allowed dimensions (%dx%d / %d pixels)",
				regW, regH, maxCaptureRegionDim, maxCaptureRegionDim, maxCaptureRegionPixels)
		}

		wantSoM := in.SoM || in.Annotate
		var somElems []platform.UIElement
		if wantSoM {
			maxElems := in.SoMMaxElements
			if maxElems <= 0 {
				maxElems = 60
			}
			if elems, _, err := deps.Platform.InspectUI(ctx, platform.UIInspectOptions{
				WindowHandle:    winHandle,
				MaxElements:     maxElems,
				InteractiveOnly: true,
			}); err == nil {
				somElems = sanitizeUIElements(elems)
			}
		}

		align32 := in.Align32 || targetTokens > 0
		targetKey := captureTargetKey(displayIdx, winHandle, regX, regY, regW, regH, in.ZoomSoMID, in.Quadrant, wantSoM, maxWidth, targetTokens, align32, in.Format)
		prevHash, prevSnapID := state.prevHash(targetKey, wantSoM)
		diffThresh := 0
		if in.DiffThreshold != nil {
			diffThresh = *in.DiffThreshold
		}

		res, err := deps.Platform.CaptureScreen(ctx, platform.ScreenCaptureOptions{
			DisplayIndex:    displayIdx,
			WindowHandle:    winHandle,
			RegionX:         regX,
			RegionY:         regY,
			RegionW:         regW,
			RegionH:         regH,
			MaxWidth:        maxWidth,
			TargetTokens:    targetTokens,
			Align32:         align32,
			Quality:         in.Quality,
			Format:          in.Format,
			SoMElements:     somElems,
			SoMMaxElements:  in.SoMMaxElements,
			SkipIfUnchanged: in.SkipIfUnchanged,
			PrevFrameHash:   prevHash,
			DiffThreshold:   diffThresh,
		})
		if err != nil {
			return nil, err
		}

		if res.Unchanged {
			res.SnapshotID = prevSnapID
			metaBytes, _ := json.Marshal(map[string]any{
				"unchanged":        true,
				"frame_hash":       res.FrameHash,
				"hamming_distance": res.HammingDistance,
				"snapshot_id":      prevSnapID,
			})
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: string(metaBytes)},
				},
			}, nil
		}

		state.set(targetKey, res)

		var textPayload string
		if in.Compact && len(res.SoM) > 0 {
			textPayload = formatCompactCaptureLegend(res)
		} else {
			metaBytes, _ := json.Marshal(res)
			textPayload = string(metaBytes)
		}

		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.ImageContent{
					Data:     res.JPEG,
					MIMEType: res.MIMEType,
				},
				&mcp.TextContent{
					Text: textPayload,
				},
			},
		}, nil
	})
}

func computeQuadrantRect(dx, dy, dw, dh int, q string) (int, int, int, int) {
	hw := dw / 2
	hh := dh / 2
	switch q {
	case "tl", "top_left":
		return dx, dy, hw, hh
	case "tr", "top_right":
		return dx + hw, dy, dw - hw, hh
	case "bl", "bottom_left":
		return dx, dy + hh, hw, dh - hh
	case "br", "bottom_right":
		return dx + hw, dy + hh, dw - hw, dh - hh
	case "center":
		return dx + dw/4, dy + dh/4, hw, hh
	default:
		return dx, dy, dw, dh
	}
}

func formatCompactCaptureLegend(res *platform.ScreenCaptureResult) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "snap=%s %dx%d (%d vtok) hash=%s scale=%.4fx%.4f\n",
		res.SnapshotID, res.ImageWidth, res.ImageHeight, res.VisualTokens, res.FrameHash, res.ScaleX, res.ScaleY)
	for i, item := range res.SoM {
		if i > 0 {
			sb.WriteString(" | ")
		}
		label := strings.TrimSpace(item.Element.Name)
		if label == "" {
			label = strings.TrimSpace(item.Element.AutomationID)
		}
		label = truncateRunes(label, 36)
		fmt.Fprintf(&sb, "[%d] %s %q", item.ID, item.Element.ControlType, label)
	}
	return sb.String()
}

type mouseActionInput struct {
	Action     string `json:"action" jsonschema:"Mouse action: move, click, double_click, right_click, middle_click, down, up, drag, or scroll"`
	X          int    `json:"x,omitempty" jsonschema:"Target X coordinate"`
	Y          int    `json:"y,omitempty" jsonschema:"Target Y coordinate"`
	EndX       int    `json:"end_x,omitempty" jsonschema:"End X coordinate (for drag)"`
	EndY       int    `json:"end_y,omitempty" jsonschema:"End Y coordinate (for drag)"`
	Button     string `json:"button,omitempty" jsonschema:"Mouse button for down/up/drag: left (default), right, or middle"`
	Delta      int    `json:"delta,omitempty" jsonschema:"Wheel scroll notches (positive = scroll up, negative = scroll down, default -3)"`
	CoordSpace string `json:"coord_space,omitempty" jsonschema:"Coordinate space: physical (default, matches ui_inspect) or screenshot (auto-mapped from last screen_capture)"`
}

type mouseActionOutput struct {
	Action    string `json:"action"`
	PhysicalX int    `json:"physical_x"`
	PhysicalY int    `json:"physical_y"`
	Status    string `json:"status"`
}

func registerMouseAction(srv *mcp.Server, deps tools.Dependencies, state *captureState) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "mouse_action",
		Title:       "Perform Mouse Action",
		Description: "Move the mouse, click, double-click, right-click, drag, or scroll on the host desktop. Use coord_space=physical for ui_inspect coordinates or coord_space=screenshot for coordinates read from the last screen_capture.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Perform Mouse Action",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in mouseActionInput) (mouseActionOutput, error) {
		px, py := in.X, in.Y
		endX, endY := in.EndX, in.EndY
		if strings.EqualFold(strings.TrimSpace(in.CoordSpace), "screenshot") {
			var err error
			px, py, err = state.mapScreenshotCoord(in.X, in.Y)
			if err != nil {
				return mouseActionOutput{}, err
			}
			if strings.EqualFold(in.Action, "drag") {
				endX, endY, err = state.mapScreenshotCoord(in.EndX, in.EndY)
				if err != nil {
					return mouseActionOutput{}, err
				}
			}
		}

		err := deps.Platform.MouseAction(ctx, platform.MouseActionRequest{
			Action: in.Action,
			X:      px,
			Y:      py,
			EndX:   endX,
			EndY:   endY,
			Button: in.Button,
			Delta:  in.Delta,
		})
		if err != nil {
			return mouseActionOutput{}, err
		}
		return mouseActionOutput{
			Action:    in.Action,
			PhysicalX: px,
			PhysicalY: py,
			Status:    "ok",
		}, nil
	})
}

type keyboardActionInput struct {
	Action string   `json:"action" jsonschema:"Keyboard action: type_text, key_press, key_combo, key_down, or key_up"`
	Text   string   `json:"text,omitempty" jsonschema:"Unicode text to type (for type_text)"`
	Key    string   `json:"key,omitempty" jsonschema:"Single key name (for key_press/key_down/key_up, e.g. enter, tab, esc, f5, a)"`
	Keys   []string `json:"keys,omitempty" jsonschema:"Simultaneous key combo (for key_combo, e.g. [\"ctrl\", \"c\"] or [\"win\", \"r\"])"`
}

type keyboardActionOutput struct {
	Action string `json:"action"`
	Status string `json:"status"`
}

func registerKeyboardAction(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "keyboard_action",
		Title:       "Perform Keyboard Action",
		Description: "Type Unicode text (supports English, Arabic, symbols, emoji) or send key presses and keyboard shortcuts (e.g. Ctrl+C, Alt+Tab, Win+R).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Perform Keyboard Action",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in keyboardActionInput) (keyboardActionOutput, error) {
		err := deps.Platform.KeyboardAction(ctx, platform.KeyboardActionRequest{
			Action: in.Action,
			Text:   in.Text,
			Key:    in.Key,
			Keys:   in.Keys,
		})
		if err != nil {
			return keyboardActionOutput{}, err
		}
		return keyboardActionOutput{Action: in.Action, Status: "ok"}, nil
	})
}

type batchStep struct {
	Type         string   `json:"type" jsonschema:"Step type: move, click, double_click, right_click, drag, scroll, ui_click, som_click, ui_wait, type_text, key_press, key_combo, or sleep"`
	X            int      `json:"x,omitempty" jsonschema:"X coordinate (for mouse steps)"`
	Y            int      `json:"y,omitempty" jsonschema:"Y coordinate (for mouse steps)"`
	EndX         int      `json:"end_x,omitempty" jsonschema:"End X coordinate (for drag)"`
	EndY         int      `json:"end_y,omitempty" jsonschema:"End Y coordinate (for drag)"`
	Delta        int      `json:"delta,omitempty" jsonschema:"Scroll wheel delta (for scroll)"`
	CoordSpace   string   `json:"coord_space,omitempty" jsonschema:"physical (default) or screenshot"`
	Name         string   `json:"name,omitempty" jsonschema:"Element name or automation_id to find (for ui_click and ui_wait)"`
	SoMID        int      `json:"som_id,omitempty" jsonschema:"Set-of-Mark badge ID from last screen_capture(som=true) (for som_click or ui_click)"`
	SnapshotID   string   `json:"snapshot_id,omitempty" jsonschema:"Optional Set-of-Mark snapshot ID for som_click"`
	Action       string   `json:"action,omitempty" jsonschema:"Click type for som_click/ui_click: click (default), double_click, or right_click"`
	ControlType  string   `json:"control_type,omitempty" jsonschema:"Optional UIA control type filter for ui_click/ui_wait (e.g. Button, Edit, MenuItem, TabItem)"`
	WindowHandle uint64   `json:"window_handle,omitempty" jsonschema:"Optional target window handle for ui_click/ui_wait"`
	Text         string   `json:"text,omitempty" jsonschema:"Text to type (for type_text)"`
	Key          string   `json:"key,omitempty" jsonschema:"Key name (for key_press)"`
	Keys         []string `json:"keys,omitempty" jsonschema:"Key combination (for key_combo)"`
	Ms           int      `json:"ms,omitempty" jsonschema:"Milliseconds to wait (for sleep max 10000; for ui_wait timeout default 5000 max 15000)"`
}

type guiBatchInput struct {
	Actions      []batchStep `json:"actions" jsonschema:"Ordered list of GUI actions to execute in one roundtrip (max 50 steps)"`
	StepDelayMs  int         `json:"step_delay_ms,omitempty" jsonschema:"Optional pause in milliseconds between steps (default 80, max 2000)"`
	CaptureAfter bool        `json:"capture_after,omitempty" jsonschema:"If true, capture and return a screenshot after the batch finishes (defaults to the active window's monitor)"`
	WindowHandle uint64      `json:"window_handle,omitempty" jsonschema:"Optional window handle to capture when capture_after=true"`
	DisplayIndex *int        `json:"display_index,omitempty" jsonschema:"Optional monitor index when capture_after=true (0=primary, -1=all monitors; omit to capture the active window's monitor)"`
	MaxWidth     int         `json:"max_width,omitempty" jsonschema:"Optional screenshot width cap when capture_after=true (default 1280)"`
	TargetTokens int         `json:"target_tokens,omitempty" jsonschema:"Optional 32x32 visual-token budget when capture_after=true (e.g. 112)"`
	Format       string      `json:"format,omitempty" jsonschema:"Optional screenshot format when capture_after=true: jpeg (default), webp, or png"`
	SoM          bool        `json:"som,omitempty" jsonschema:"Draw post-downscale Set-of-Mark badges on capture_after screenshot"`
}

func registerGUIBatch(srv *mcp.Server, deps tools.Dependencies, state *captureState) {
	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:        "gui_batch",
		Title:       "Execute Multi-Step GUI Batch",
		Description: "Execute a sequence of mouse clicks, som_click (Set-of-Mark ID click), ui_click (live semantic lookup), typing, key combos, and short sleeps in one fast tool call, emitting live progress notifications and optionally returning a screenshot (capture_after=true).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Execute Multi-Step GUI Batch",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in guiBatchInput) (*mcp.CallToolResult, error) {
		if len(in.Actions) == 0 {
			return nil, errors.New("actions list must not be empty")
		}
		if len(in.Actions) > 50 {
			return nil, errors.New("actions list exceeds maximum of 50 steps")
		}
		stepDelay := in.StepDelayMs
		if stepDelay <= 0 {
			stepDelay = 80
		}
		if stepDelay > 2000 {
			stepDelay = 2000
		}

		clientName := tools.ClientNameFromContext(ctx)
		totalSteps := float64(len(in.Actions))

		for idx, step := range in.Actions {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			default:
			}

			kind := strings.ToLower(strings.TrimSpace(step.Type))
			stepLabel := fmt.Sprintf("Step %d/%d (%s)", idx+1, len(in.Actions), kind)
			tools.ReportProgress(ctx, float64(idx+1), totalSteps, stepLabel)

			switch kind {
			case "sleep", "wait":
				ms := step.Ms
				if ms <= 0 {
					ms = 250
				}
				if ms > 10000 {
					ms = 10000
				}
				select {
				case <-time.After(time.Duration(ms) * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			case "move", "click", "double_click", "right_click", "middle_click", "drag", "scroll":
				if deps.OnActivity != nil {
					deps.OnActivity("gui_batch", fmt.Sprintf("%s · %s", clientName, stepLabel))
				}
				px, py := step.X, step.Y
				endX, endY := step.EndX, step.EndY
				if strings.EqualFold(strings.TrimSpace(step.CoordSpace), "screenshot") {
					var err error
					px, py, err = state.mapScreenshotCoord(step.X, step.Y)
					if err != nil {
						return nil, fmt.Errorf("step %d: %w", idx+1, err)
					}
					if kind == "drag" {
						endX, endY, err = state.mapScreenshotCoord(step.EndX, step.EndY)
						if err != nil {
							return nil, fmt.Errorf("step %d: %w", idx+1, err)
						}
					}
				}
				if err := deps.Platform.MouseAction(ctx, platform.MouseActionRequest{
					Action: kind,
					X:      px,
					Y:      py,
					EndX:   endX,
					EndY:   endY,
					Delta:  step.Delta,
				}); err != nil {
					return nil, fmt.Errorf("step %d (%s): %w", idx+1, kind, err)
				}
			case "som_click":
				if deps.OnActivity != nil {
					deps.OnActivity("gui_batch", fmt.Sprintf("%s · Step %d/%d (click #%d)", clientName, idx+1, len(in.Actions), step.SoMID))
				}
				el, _, err := state.resolveSoM(step.SnapshotID, step.SoMID)
				if err != nil {
					return nil, fmt.Errorf("step %d (som_click #%d): %w", idx+1, step.SoMID, err)
				}
				clickAct, err := normalizeClickAction(step.Action)
				if err != nil {
					return nil, fmt.Errorf("step %d: %w", idx+1, err)
				}
				if err := deps.Platform.MouseAction(ctx, platform.MouseActionRequest{
					Action: clickAct,
					X:      el.CenterX,
					Y:      el.CenterY,
				}); err != nil {
					return nil, fmt.Errorf("step %d (som_click #%d): %w", idx+1, step.SoMID, err)
				}
			case "ui_click":
				var el platform.UIElement
				var err error
				if step.SoMID > 0 {
					if deps.OnActivity != nil {
						deps.OnActivity("gui_batch", fmt.Sprintf("%s · Step %d/%d (click #%d)", clientName, idx+1, len(in.Actions), step.SoMID))
					}
					el, _, err = state.resolveSoM(step.SnapshotID, step.SoMID)
					if err != nil {
						return nil, fmt.Errorf("step %d (ui_click som_id=%d): %w", idx+1, step.SoMID, err)
					}
				} else {
					if deps.OnActivity != nil {
						deps.OnActivity("gui_batch", fmt.Sprintf("%s · Step %d/%d (click %s)", clientName, idx+1, len(in.Actions), step.Name))
					}
					el, err = findUIElement(ctx, deps.Platform, step.WindowHandle, step.Name, step.ControlType)
					if err != nil {
						return nil, fmt.Errorf("step %d (ui_click %q): %w", idx+1, step.Name, err)
					}
				}
				clickAct, err := normalizeClickAction(step.Action)
				if err != nil {
					return nil, fmt.Errorf("step %d: %w", idx+1, err)
				}
				if err := deps.Platform.MouseAction(ctx, platform.MouseActionRequest{
					Action: clickAct,
					X:      el.CenterX,
					Y:      el.CenterY,
				}); err != nil {
					return nil, fmt.Errorf("step %d (ui_click): %w", idx+1, err)
				}
			case "ui_wait":
				if deps.OnActivity != nil {
					deps.OnActivity("gui_batch", fmt.Sprintf("%s · Step %d/%d (waiting %s)", clientName, idx+1, len(in.Actions), step.Name))
				}
				timeoutMs := step.Ms
				if timeoutMs <= 0 {
					timeoutMs = 5000
				}
				if timeoutMs > 15000 {
					timeoutMs = 15000
				}
				deadline := time.Now().Add(time.Duration(timeoutMs) * time.Millisecond)
				var found bool
				for time.Now().Before(deadline) {
					if _, err := findUIElement(ctx, deps.Platform, step.WindowHandle, step.Name, step.ControlType); err == nil {
						found = true
						break
					}
					select {
					case <-time.After(150 * time.Millisecond):
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				if !found {
					return nil, fmt.Errorf("step %d (ui_wait %q): timed out after %dms waiting for element", idx+1, step.Name, timeoutMs)
				}
			case "type_text", "key_press", "key_combo", "key_down", "key_up":
				if deps.OnActivity != nil {
					deps.OnActivity("gui_batch", fmt.Sprintf("%s · %s", clientName, stepLabel))
				}
				if err := deps.Platform.KeyboardAction(ctx, platform.KeyboardActionRequest{
					Action: kind,
					Text:   step.Text,
					Key:    step.Key,
					Keys:   step.Keys,
				}); err != nil {
					return nil, fmt.Errorf("step %d (%s): %w", idx+1, kind, err)
				}
			default:
				return nil, fmt.Errorf("step %d: unsupported action type %q", idx+1, step.Type)
			}

			if idx < len(in.Actions)-1 && kind != "sleep" && kind != "wait" {
				select {
				case <-time.After(time.Duration(stepDelay) * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		}

		summary := map[string]any{
			"steps_executed": len(in.Actions),
			"status":         "ok",
		}
		var content []mcp.Content

		if in.CaptureAfter {
			select {
			case <-time.After(120 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			displayIdx := -2 // Active foreground window's monitor by default.
			if in.DisplayIndex != nil {
				displayIdx = *in.DisplayIndex
			}
			var somElems []platform.UIElement
			if in.SoM {
				if elems, _, err := deps.Platform.InspectUI(ctx, platform.UIInspectOptions{
					WindowHandle:    in.WindowHandle,
					MaxElements:     60,
					InteractiveOnly: true,
				}); err == nil {
					somElems = sanitizeUIElements(elems)
				}
			}
			align32 := in.TargetTokens > 0
			res, err := deps.Platform.CaptureScreen(ctx, platform.ScreenCaptureOptions{
				DisplayIndex: displayIdx,
				WindowHandle: in.WindowHandle,
				MaxWidth:     in.MaxWidth,
				TargetTokens: in.TargetTokens,
				Align32:      align32,
				Quality:      75,
				Format:       in.Format,
				SoMElements:  somElems,
			})
			if err == nil {
				batchKey := captureTargetKey(displayIdx, in.WindowHandle, 0, 0, 0, 0, 0, "", in.SoM, in.MaxWidth, in.TargetTokens, align32, in.Format)
				state.set(batchKey, res)
				content = append(content, &mcp.ImageContent{
					Data:     res.JPEG,
					MIMEType: res.MIMEType,
				})
				summary["capture"] = res
			}
		}

		b, _ := json.Marshal(summary)
		content = append(content, &mcp.TextContent{Text: string(b)})
		return &mcp.CallToolResult{Content: content}, nil
	})
}

type uiInspectInput struct {
	WindowHandle     uint64   `json:"window_handle,omitempty" jsonschema:"Optional window handle to inspect (default: currently active foreground window)"`
	InteractiveOnly  *bool    `json:"interactive_only,omitempty" jsonschema:"Filter to interactive clickable/editable controls natively in UIA (default true)"`
	Query            string   `json:"query,omitempty" jsonschema:"Optional case-insensitive substring filter on element name or automation_id"`
	MaxElements      int      `json:"max_elements,omitempty" jsonschema:"Maximum elements to return (default 150, max 400)"`
	ElementBudget    int      `json:"element_budget,omitempty" jsonschema:"Early-stop UIA tree scan budget to avoid stalling on large Electron/browser DOMs (default 2500)"`
	ExcludeProcesses []string `json:"exclude_processes,omitempty" jsonschema:"Optional process names to exclude"`
	Format           string   `json:"format,omitempty" jsonschema:"Output format: json (default) or compact (4x fewer tokens, single text block without duplicated structured JSON)"`
}

type uiInspectOutput struct {
	WindowTitle string               `json:"window_title"`
	Count       int                  `json:"count"`
	Elements    []platform.UIElement `json:"elements"`
}

func registerUIInspect(srv *mcp.Server, deps tools.Dependencies) {
	tools.RegisterRaw(srv, deps, &mcp.Tool{
		Name:        "ui_inspect",
		Title:       "Inspect UI Accessibility Tree",
		Description: "Fast UI Automation inspection of the active or target window, returning interactive controls with names, roles, and physical coordinates. Pass format=compact for ~4x fewer tokens (recommended for mobile VLMs).",
		Annotations: &mcp.ToolAnnotations{
			Title:         "Inspect UI Accessibility Tree",
			ReadOnlyHint:  true,
			OpenWorldHint: tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in uiInspectInput) (*mcp.CallToolResult, error) {
		interOnly := true
		if in.InteractiveOnly != nil {
			interOnly = *in.InteractiveOnly
		}
		maxElems := in.MaxElements
		if maxElems <= 0 && strings.EqualFold(strings.TrimSpace(in.Format), "compact") {
			maxElems = 60
		}
		elems, title, err := deps.Platform.InspectUI(ctx, platform.UIInspectOptions{
			WindowHandle:     in.WindowHandle,
			MaxElements:      maxElems,
			InteractiveOnly:  interOnly,
			Query:            in.Query,
			ElementBudget:    in.ElementBudget,
			ExcludeProcesses: in.ExcludeProcesses,
		})
		if err != nil {
			return nil, err
		}
		title = sanitize.Label(title)
		elems = sanitizeUIElements(elems)

		// Compact format omits StructuredContent completely to avoid duplicating JSON in model context.
		if strings.EqualFold(strings.TrimSpace(in.Format), "compact") {
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: formatCompactUIElements(title, elems)},
				},
			}, nil
		}

		out := uiInspectOutput{
			WindowTitle: title,
			Count:       len(elems),
			Elements:    elems,
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: string(b)}},
			StructuredContent: json.RawMessage(b),
		}, nil
	})
}

func formatCompactUIElements(title string, elems []platform.UIElement) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "window=%q count=%d\n", title, len(elems))
	for i, el := range elems {
		name := truncateRunes(strings.TrimSpace(el.Name), 64)
		if el.AutomationID != "" && !strings.EqualFold(el.AutomationID, name) {
			fmt.Fprintf(&sb, "#%d %s %q (id=%s) [%d,%d %dx%d]\n",
				i+1, el.ControlType, name, el.AutomationID, el.CenterX, el.CenterY, el.Width, el.Height)
		} else {
			fmt.Fprintf(&sb, "#%d %s %q [%d,%d %dx%d]\n",
				i+1, el.ControlType, name, el.CenterX, el.CenterY, el.Width, el.Height)
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

type uiClickInput struct {
	Name         string `json:"name,omitempty" jsonschema:"Visible label, name, or automation_id of the UI element to click (case-insensitive; optional if som_id is provided)"`
	SoMID        int    `json:"som_id,omitempty" jsonschema:"Set-of-Mark badge ID from screen_capture(som=true) to click directly without coordinate math"`
	SnapshotID   string `json:"snapshot_id,omitempty" jsonschema:"Optional Set-of-Mark snapshot ID for som_id"`
	ControlType  string `json:"control_type,omitempty" jsonschema:"Optional control type filter (e.g. Button, Edit, MenuItem, TabItem, Hyperlink)"`
	Action       string `json:"action,omitempty" jsonschema:"Click type: click (default), double_click, or right_click"`
	WindowHandle uint64 `json:"window_handle,omitempty" jsonschema:"Optional target window handle (default: active foreground window)"`
}

type uiClickOutput struct {
	Element platform.UIElement `json:"element"`
	SoMID   int                `json:"som_id,omitempty"`
	Action  string             `json:"action"`
	Status  string             `json:"status"`
}

func registerUIClick(srv *mcp.Server, deps tools.Dependencies, state *captureState) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "ui_click",
		Title:       "Click UI Element by Name or SoM ID",
		Description: "Click a UI element either by Set-of-Mark som_id (from screen_capture with som=true) or by live UI Automation lookup via name/automation_id.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Click UI Element by Name or SoM ID",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(ctx context.Context, in uiClickInput) (uiClickOutput, error) {
		act, err := normalizeClickAction(in.Action)
		if err != nil {
			return uiClickOutput{}, err
		}

		var el platform.UIElement
		if in.SoMID > 0 {
			el, _, err = state.resolveSoM(in.SnapshotID, in.SoMID)
			if err != nil {
				return uiClickOutput{}, err
			}
		} else {
			if strings.TrimSpace(in.Name) == "" {
				return uiClickOutput{}, errors.New("either som_id or name is required")
			}
			el, err = findUIElement(ctx, deps.Platform, in.WindowHandle, in.Name, in.ControlType)
			if err != nil {
				return uiClickOutput{}, err
			}
		}

		if err := deps.Platform.MouseAction(ctx, platform.MouseActionRequest{
			Action: act,
			X:      el.CenterX,
			Y:      el.CenterY,
		}); err != nil {
			return uiClickOutput{}, err
		}
		return uiClickOutput{Element: sanitizeUIElement(el), SoMID: in.SoMID, Action: act, Status: "ok"}, nil
	})
}

func normalizeClickAction(raw string) (string, error) {
	act := strings.ToLower(strings.TrimSpace(raw))
	if act == "" {
		return "click", nil
	}
	switch act {
	case "click", "double_click", "right_click":
		return act, nil
	default:
		return "", fmt.Errorf("unsupported ui_click action %q (use click, double_click, or right_click)", raw)
	}
}

func findUIElement(ctx context.Context, plat platform.Platform, hwnd uint64, name, controlType string) (platform.UIElement, error) {
	target := strings.ToLower(strings.TrimSpace(name))
	if target == "" {
		return platform.UIElement{}, errors.New("element name is required")
	}
	ctype := strings.ToLower(strings.TrimSpace(controlType))

	// First search interactive controls (fast and high signal), then fall back to all controls.
	for _, interOnly := range []bool{true, false} {
		elems, _, err := plat.InspectUI(ctx, platform.UIInspectOptions{
			WindowHandle:    hwnd,
			MaxElements:     80,
			InteractiveOnly: interOnly,
			Query:           name,
		})
		if err != nil {
			return platform.UIElement{}, err
		}
		bestScore := -1
		var best platform.UIElement
		for _, el := range elems {
			if ctype != "" && !strings.EqualFold(el.ControlType, ctype) {
				continue
			}
			score := 0
			nLow := strings.ToLower(strings.TrimSpace(el.Name))
			aLow := strings.ToLower(strings.TrimSpace(el.AutomationID))
			if nLow == target || aLow == target {
				score += 100
			} else if strings.HasPrefix(nLow, target) || strings.HasPrefix(aLow, target) {
				score += 50
			} else {
				score += 10
			}
			if el.Enabled {
				score += 20
			}
			if score > bestScore {
				bestScore = score
				best = el
			}
		}
		if bestScore >= 0 {
			return best, nil
		}
	}
	return platform.UIElement{}, fmt.Errorf("no UI element found matching %q", name)
}
