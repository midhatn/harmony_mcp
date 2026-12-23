//go:build darwin

// SPDX-License-Identifier: MIT

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type darwinBackend struct {
	smoothMouse bool
}

// New returns the pure-Go macOS Platform implementation using screencapture,
// pbcopy/pbpaste, and osascript (JXA) with strict argv arrays and zero CGO.
func New() Platform {
	return &darwinBackend{smoothMouse: true}
}

func (b *darwinBackend) InitDPI() error         { return nil }
func (b *darwinBackend) SetSmoothMouse(en bool) { b.smoothMouse = en }
func (b *darwinBackend) Close() error           { return nil }

func (b *darwinBackend) SystemInfo(_ context.Context) (*SystemInfo, error) {
	return collectUnixSystemInfo(), nil
}

func (b *darwinBackend) ListProcesses(_ context.Context, filter string) ([]ProcessInfo, error) {
	return listProcessesUnix(filter)
}

func (b *darwinBackend) KillProcess(_ context.Context, pid uint32, force bool) error {
	return killUnixProcess(pid, force)
}

func runDarwinCmd(ctx context.Context, timeout time.Duration, stdin string, name string, args ...string) ([]byte, error) {
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(execCtx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%s failed: %w (%s)", name, err, msg)
		}
		return nil, fmt.Errorf("%s failed: %w", name, err)
	}
	return stdout.Bytes(), nil
}

// runJXA runs a compile-time constant JXA script via `osascript -l JavaScript`
// passing all dynamic parameters strictly through the OS argv array after `--`.
func runJXA(ctx context.Context, timeout time.Duration, script string, argv ...string) ([]byte, error) {
	args := make([]string, 0, 5+len(argv))
	args = append(args, "-l", "JavaScript", "-e", script, "--")
	args = append(args, argv...)
	return runDarwinCmd(ctx, timeout, "", "osascript", args...)
}

// ClipboardGet reads clipboard text via pbpaste.
func (b *darwinBackend) ClipboardGet(ctx context.Context) (string, error) {
	out, err := runDarwinCmd(ctx, 5*time.Second, "", "pbpaste")
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ClipboardSet writes clipboard text via stdin to pbcopy.
func (b *darwinBackend) ClipboardSet(ctx context.Context, text string) error {
	_, err := runDarwinCmd(ctx, 5*time.Second, text, "pbcopy")
	return err
}

const jxaListDisplaysScript = `
ObjC.import('AppKit');
function run(argv) {
  var screens = $.NSScreen.screens;
  var out = [];
  for (var i = 0; i < screens.count; i++) {
    var s = screens.objectAtIndex(i);
    var f = s.frame;
    var scale = s.backingScaleFactor;
    out.push({
      index: i,
      name: 'Display ' + (i + 1),
      primary: (i === 0),
      x: Math.round(f.origin.x),
      y: Math.round(f.origin.y),
      width: Math.round(f.size.width),
      height: Math.round(f.size.height),
      scale_factor: scale
    });
  }
  return JSON.stringify(out);
}
`

// ListDisplays enumerates macOS screens via AppKit NSScreen in JXA.
func (b *darwinBackend) ListDisplays(ctx context.Context) ([]DisplayInfo, error) {
	out, err := runJXA(ctx, 6*time.Second, jxaListDisplaysScript)
	if err != nil {
		return nil, err
	}
	return parseDarwinDisplaysJSON(out)
}

// CaptureScreen captures a display, window, or region using macOS `screencapture`
// and runs the shared post-capture pipeline (WebP/PNG/JPEG, dHash, SoM),
// accounting for secondary display origins and Retina backingScaleFactor.
func (b *darwinBackend) CaptureScreen(ctx context.Context, opts ScreenCaptureOptions) (*ScreenCaptureResult, error) {
	originX, originY := 0, 0
	logicalW, logicalH := 0, 0

	if opts.RegionW > 0 && opts.RegionH > 0 {
		originX, originY = opts.RegionX, opts.RegionY
		logicalW, logicalH = opts.RegionW, opts.RegionH
	} else if opts.WindowHandle == 0 && opts.DisplayIndex >= 0 {
		if displays, dErr := b.ListDisplays(ctx); dErr == nil && len(displays) > 0 {
			if opts.DisplayIndex >= len(displays) {
				return nil, fmt.Errorf("display_index %d out of range (found %d displays)", opts.DisplayIndex, len(displays))
			}
			d := displays[opts.DisplayIndex]
			originX, originY = d.X, d.Y
			logicalW, logicalH = d.Width, d.Height
		}
	}

	tmpFile, err := os.CreateTemp("", "harmony-mac-cap-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	args := buildDarwinScreencaptureArgs(opts, tmpPath)
	if _, err := runDarwinCmd(ctx, 10*time.Second, "", "screencapture", args...); err != nil {
		return nil, err
	}
	rawPNG, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, err
	}
	rgba, err := decodePNGToRGBA(rawPNG)
	if err != nil {
		return nil, err
	}

	origSoM := opts.SoMElements
	procOpts := opts
	procOriginX, procOriginY := originX, originY
	scaledRetina := false
	if logicalW > 0 && logicalH > 0 {
		scaledElems, pOX, pOY, sx, sy := scaleDarwinSoMForRetina(origSoM, originX, originY, logicalW, logicalH, rgba.Bounds().Dx(), rgba.Bounds().Dy())
		if sx >= 1.2 || sy >= 1.2 {
			scaledRetina = true
			procOpts.SoMElements = scaledElems
			procOriginX, procOriginY = pOX, pOY
		}
	}

	res, err := ProcessCapturedFrame(rgba, procOriginX, procOriginY, procOpts)
	if err != nil {
		return nil, err
	}
	if scaledRetina {
		restoreDarwinLogicalResult(res, originX, originY, logicalW, logicalH, origSoM)
	}
	return res, nil
}

const jxaMouseActionScript = `
ObjC.import('CoreGraphics');
function run(argv) {
  var action = argv[0];
  var x = parseFloat(argv[1] || '0');
  var y = parseFloat(argv[2] || '0');
  var endX = parseFloat(argv[3] || '0');
  var endY = parseFloat(argv[4] || '0');
  var button = (argv[5] || 'left').toLowerCase();
  var delta = parseInt(argv[6] || '-3', 10);

  var pt = $.CGPointMake(x, y);
  var btn = $.kCGMouseButtonLeft;
  var evDown = $.kCGEventLeftMouseDown;
  var evUp = $.kCGEventLeftMouseUp;
  var evDrag = $.kCGEventLeftMouseDragged;
  if (button === 'right') {
    btn = $.kCGMouseButtonRight;
    evDown = $.kCGEventRightMouseDown;
    evUp = $.kCGEventRightMouseUp;
    evDrag = $.kCGEventRightMouseDragged;
  } else if (button === 'middle') {
    btn = $.kCGMouseButtonCenter;
    evDown = $.kCGEventOtherMouseDown;
    evUp = $.kCGEventOtherMouseUp;
    evDrag = $.kCGEventOtherMouseDragged;
  }

  function post(ev) {
    if (ev) {
      $.CGEventPost($.kCGHIDEventTap, ev);
    }
  }
  function moveTo(px, py) {
    post($.CGEventCreateMouseEvent(null, $.kCGEventMouseMoved, $.CGPointMake(px, py), $.kCGMouseButtonLeft));
  }

  if (action === 'move') {
    moveTo(x, y);
  } else if (action === 'click') {
    moveTo(x, y);
    post($.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseDown, pt, $.kCGMouseButtonLeft));
    post($.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseUp, pt, $.kCGMouseButtonLeft));
  } else if (action === 'double_click') {
    moveTo(x, y);
    for (var c = 1; c <= 2; c++) {
      var d = $.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseDown, pt, $.kCGMouseButtonLeft);
      $.CGEventSetIntegerValueField(d, $.kCGMouseEventClickState, c);
      post(d);
      var u = $.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseUp, pt, $.kCGMouseButtonLeft);
      $.CGEventSetIntegerValueField(u, $.kCGMouseEventClickState, c);
      post(u);
    }
  } else if (action === 'right_click') {
    moveTo(x, y);
    post($.CGEventCreateMouseEvent(null, $.kCGEventRightMouseDown, pt, $.kCGMouseButtonRight));
    post($.CGEventCreateMouseEvent(null, $.kCGEventRightMouseUp, pt, $.kCGMouseButtonRight));
  } else if (action === 'middle_click') {
    moveTo(x, y);
    post($.CGEventCreateMouseEvent(null, $.kCGEventOtherMouseDown, pt, $.kCGMouseButtonCenter));
    post($.CGEventCreateMouseEvent(null, $.kCGEventOtherMouseUp, pt, $.kCGMouseButtonCenter));
  } else if (action === 'down') {
    moveTo(x, y);
    post($.CGEventCreateMouseEvent(null, evDown, pt, btn));
  } else if (action === 'up') {
    moveTo(x, y);
    post($.CGEventCreateMouseEvent(null, evUp, pt, btn));
  } else if (action === 'drag') {
    moveTo(x, y);
    post($.CGEventCreateMouseEvent(null, evDown, pt, btn));
    var endPt = $.CGPointMake(endX, endY);
    post($.CGEventCreateMouseEvent(null, evDrag, endPt, btn));
    post($.CGEventCreateMouseEvent(null, evUp, endPt, btn));
  } else if (action === 'scroll') {
    if (x !== 0 || y !== 0) {
      moveTo(x, y);
    }
    var ev = $.CGEventCreateScrollWheelEvent(null, $.kCGScrollEventUnitLine, 1, delta);
    post(ev);
  } else {
    throw new Error('unsupported mouse action: ' + action);
  }
  return 'ok';
}
`

// MouseAction executes mouse movement, clicks, drags, and scroll events via CoreGraphics JXA.
func (b *darwinBackend) MouseAction(ctx context.Context, req MouseActionRequest) error {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	switch act {
	case "move", "click", "double_click", "right_click", "middle_click", "down", "up", "drag", "scroll":
	default:
		return fmt.Errorf("unsupported mouse action %q", req.Action)
	}
	delta := req.Delta
	if delta == 0 {
		delta = -3
	}
	btn := strings.ToLower(strings.TrimSpace(req.Button))
	if btn == "" {
		btn = "left"
	}
	_, err := runJXA(ctx, 8*time.Second, jxaMouseActionScript,
		act,
		strconv.Itoa(req.X),
		strconv.Itoa(req.Y),
		strconv.Itoa(req.EndX),
		strconv.Itoa(req.EndY),
		btn,
		strconv.Itoa(delta),
	)
	return err
}

const jxaKeyboardActionScript = `
ObjC.import('CoreGraphics');
function run(argv) {
  var mode = argv[0];
  if (mode === 'cg_key_down' || mode === 'cg_key_up') {
    var keyCode = parseInt(argv[1], 10);
    var isDown = (mode === 'cg_key_down');
    var ev = $.CGEventCreateKeyboardEvent(null, keyCode, isDown);
    if (!ev) {
      throw new Error('CGEventCreateKeyboardEvent failed for keyCode ' + keyCode);
    }
    $.CGEventPost($.kCGHIDEventTap, ev);
    return 'ok';
  }
  var se = Application('System Events');
  if (mode === 'type_text') {
    se.keystroke(argv[1] || '');
    return 'ok';
  }
  var mods = [];
  if (argv[3]) {
    mods = argv[3].split(',').filter(function(x) { return x.length > 0; });
  }
  var opts = mods.length > 0 ? { using: mods } : {};
  if (mode === 'key_code') {
    se.keyCode(parseInt(argv[1], 10), opts);
    return 'ok';
  }
  if (mode === 'keystroke') {
    se.keystroke(argv[1], opts);
    return 'ok';
  }
  throw new Error('unsupported keyboard mode: ' + mode);
}
`

// KeyboardAction sends text, single keys, key hold/release via CoreGraphics CGEvent, or key combos via JXA.
func (b *darwinBackend) KeyboardAction(ctx context.Context, req KeyboardActionRequest) error {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	switch act {
	case "type_text":
		if req.Text == "" {
			return nil
		}
		_, err := runJXA(ctx, 12*time.Second, jxaKeyboardActionScript, "type_text", req.Text, "", "")
		return err
	case "key_down", "key_up":
		code, ok := mapDarwinKeyCode(req.Key)
		if !ok {
			return fmt.Errorf("unknown macOS key %q for %s", req.Key, act)
		}
		mode := "cg_key_down"
		if act == "key_up" {
			mode = "cg_key_up"
		}
		_, err := runJXA(ctx, 8*time.Second, jxaKeyboardActionScript, mode, strconv.Itoa(code), "", "")
		return err
	case "key_press":
		if code, ok := mapDarwinKeyCode(req.Key); ok {
			_, err := runJXA(ctx, 8*time.Second, jxaKeyboardActionScript, "key_code", strconv.Itoa(code), "", "")
			return err
		}
		k := strings.TrimSpace(req.Key)
		if len([]rune(k)) == 1 {
			_, err := runJXA(ctx, 8*time.Second, jxaKeyboardActionScript, "keystroke", k, "", "")
			return err
		}
		return fmt.Errorf("unknown macOS key %q", req.Key)
	case "key_combo":
		if len(req.Keys) == 0 {
			return errors.New("keys list is required for key_combo")
		}
		var mods []string
		var mainKey string
		for _, k := range req.Keys {
			if mod, ok := mapDarwinModifier(k); ok {
				mods = append(mods, mod)
			} else {
				mainKey = k
			}
		}
		if mainKey == "" {
			return errors.New("key_combo requires a non-modifier key")
		}
		modStr := strings.Join(mods, ",")
		if code, ok := mapDarwinKeyCode(mainKey); ok {
			_, err := runJXA(ctx, 8*time.Second, jxaKeyboardActionScript, "key_code", strconv.Itoa(code), "", modStr)
			return err
		}
		k := strings.TrimSpace(mainKey)
		if len([]rune(k)) == 1 {
			_, err := runJXA(ctx, 8*time.Second, jxaKeyboardActionScript, "keystroke", k, "", modStr)
			return err
		}
		return fmt.Errorf("unknown macOS key %q", mainKey)
	default:
		return fmt.Errorf("unsupported keyboard action %q", req.Action)
	}
}

const jxaListWindowsScript = `
function run(argv) {
  var se = Application('System Events');
  var procs = se.applicationProcesses.whose({ backgroundOnly: false })();
  var out = [];
  for (var i = 0; i < procs.length; i++) {
    var p = procs[i];
    var pName = '';
    var pid = 0;
    var active = false;
    try { pName = p.name(); } catch (e) {}
    try { pid = p.unixId(); } catch (e) {}
    try { active = !!p.frontmost(); } catch (e) {}
    var wins = [];
    try { wins = p.windows(); } catch (e) { continue; }
    for (var j = 0; j < wins.length; j++) {
      var w = wins[j];
      var title = '';
      var pos = [0, 0];
      var sz = [0, 0];
      try { title = w.name() || ''; } catch (e) {}
      if (!title) continue;
      try { pos = w.position(); } catch (e) {}
      try { sz = w.size(); } catch (e) {}
      out.push({
        handle: pid * 1000 + j + 1,
        title: String(title),
        process: String(pName),
        pid: pid,
        x: Math.round(pos[0] || 0),
        y: Math.round(pos[1] || 0),
        width: Math.round(sz[0] || 0),
        height: Math.round(sz[1] || 0),
        active: active && j === 0,
        minimized: false,
        maximized: false
      });
    }
  }
  return JSON.stringify(out);
}
`

// ListWindows lists visible macOS application windows via JXA System Events.
func (b *darwinBackend) ListWindows(ctx context.Context, filter string) ([]WindowInfo, error) {
	out, err := runJXA(ctx, 8*time.Second, jxaListWindowsScript)
	if err != nil {
		return nil, err
	}
	return parseDarwinWindowsJSON(out, filter, nil)
}

const jxaManageWindowScript = `
function run(argv) {
  var pid = parseInt(argv[0] || '0', 10);
  var action = argv[1];
  var x = parseInt(argv[2] || '0', 10);
  var y = parseInt(argv[3] || '0', 10);
  var w = parseInt(argv[4] || '0', 10);
  var h = parseInt(argv[5] || '0', 10);
  var winIdx = parseInt(argv[6] || '0', 10);
  var expectedTitle = argv[7] || '';

  var se = Application('System Events');
  var procs = se.applicationProcesses.whose({ unixId: pid })();
  if (!procs || procs.length === 0) {
    throw new Error('process not found for pid ' + pid);
  }
  var p = procs[0];
  var wins = p.windows();
  if (!wins || wins.length === 0) {
    if (action === 'focus') {
      p.frontmost = true;
      return 'ok';
    }
    throw new Error('no windows found for pid ' + pid);
  }
  if (winIdx < 0 || winIdx >= wins.length) {
    winIdx = 0;
  }
  var win = wins[winIdx];
  if (expectedTitle) {
    try {
      if (String(win.name() || '') !== expectedTitle) {
        for (var k = 0; k < wins.length; k++) {
          try {
            if (String(wins[k].name() || '') === expectedTitle) {
              win = wins[k];
              break;
            }
          } catch (e) {}
        }
      }
    } catch (e) {}
  }
  if (action === 'focus') {
    p.frontmost = true;
    try { win.actions.byName('AXRaise').perform(); } catch (e) {}
    return 'ok';
  }
  if (action === 'move_resize') {
    win.position = [x, y];
    win.size = [w, h];
    p.frontmost = true;
    try { win.actions.byName('AXRaise').perform(); } catch (e) {}
  } else if (action === 'minimize') {
    try { win.attributes.byName('AXMinimized').value = true; } catch (e) {}
  } else if (action === 'restore') {
    try { win.attributes.byName('AXMinimized').value = false; } catch (e) {}
    p.frontmost = true;
    try { win.actions.byName('AXRaise').perform(); } catch (e) {}
  } else if (action === 'maximize') {
    try { win.attributes.byName('AXFullScreen').value = true; } catch (e) {}
    p.frontmost = true;
  } else if (action === 'close') {
    var btns = win.buttons.whose({ subrole: 'AXCloseButton' })();
    if (btns && btns.length > 0) { btns[0].click(); }
  } else {
    throw new Error('unsupported window action: ' + action);
  }
  return 'ok';
}
`

// ManageWindow manages a macOS window via JXA System Events, targeting the exact window index.
func (b *darwinBackend) ManageWindow(ctx context.Context, req WindowManageRequest) (*WindowInfo, error) {
	wins, err := b.ListWindows(ctx, "")
	if err != nil {
		return nil, err
	}
	var target *WindowInfo
	if req.Handle != 0 {
		for i := range wins {
			if wins[i].Handle == req.Handle {
				target = &wins[i]
				break
			}
		}
	} else if strings.TrimSpace(req.TitleContains) != "" {
		matches := filterWindows(wins, req.TitleContains, nil)
		if len(matches) > 0 {
			target = &matches[0]
		}
	}
	if target == nil {
		return nil, errors.New("matching window not found")
	}
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if act == "move_resize" && (req.Width <= 0 || req.Height <= 0) {
		return nil, errors.New("width and height must be > 0 for move_resize")
	}
	winIdx := darwinWindowIndexFromHandle(target.Handle)
	if _, err := runJXA(ctx, 8*time.Second, jxaManageWindowScript,
		strconv.FormatUint(uint64(target.PID), 10),
		act,
		strconv.Itoa(req.X),
		strconv.Itoa(req.Y),
		strconv.Itoa(req.Width),
		strconv.Itoa(req.Height),
		strconv.Itoa(winIdx),
		target.Title,
	); err != nil {
		return nil, err
	}
	return target, nil
}

const jxaInspectUIScript = `
function run(argv) {
  var targetPid = parseInt(argv[0] || '0', 10);
  var maxElems = parseInt(argv[1] || '100', 10);
  var excluded = {};
  if (argv[2]) {
    argv[2].split(',').forEach(function(n) {
      var s = n.trim().toLowerCase();
      if (s) excluded[s] = true;
    });
  }
  var winIdx = parseInt(argv[3] || '0', 10);

  var se = Application('System Events');
  var proc = null;
  if (targetPid > 0) {
    var ps = se.applicationProcesses.whose({ unixId: targetPid })();
    if (ps && ps.length > 0) proc = ps[0];
  } else {
    var fp = se.applicationProcesses.whose({ frontmost: true })();
    if (fp && fp.length > 0) proc = fp[0];
  }
  if (!proc) {
    return JSON.stringify({ title: '', process: '', elements: [] });
  }
  var pName = '';
  try { pName = String(proc.name() || ''); } catch (e) {}
  if (excluded[pName.toLowerCase()]) {
    return JSON.stringify({ title: '', process: pName, excluded: true, elements: [] });
  }
  var wins = [];
  try { wins = proc.windows(); } catch (e) {}
  if (!wins || wins.length === 0) {
    return JSON.stringify({ title: pName, process: pName, elements: [] });
  }
  if (winIdx < 0 || winIdx >= wins.length) {
    winIdx = 0;
  }
  var win = wins[winIdx];
  var title = pName;
  try { title = String(win.name() || pName); } catch (e) {}

  var out = [];
  var elems = [];
  try { elems = win.entireContents(); } catch (e) {}
  var limit = Math.min(elems.length, 400);
  for (var i = 0; i < limit && out.length < maxElems; i++) {
    var el = elems[i];
    try {
      var pos = el.position();
      var sz = el.size();
      if (!pos || !sz || sz[0] <= 1 || sz[1] <= 1) continue;
      var role = String(el.role() || 'Element').replace(/^AX/, '');
      var name = '';
      try { name = String(el.title() || el.description() || el.name() || ''); } catch (e2) {}
      var x = Math.round(pos[0]), y = Math.round(pos[1]);
      var w = Math.round(sz[0]), h = Math.round(sz[1]);
      out.push({
        name: name,
        control_type: role,
        x: x, y: y, width: w, height: h,
        center_x: Math.round(x + w / 2),
        center_y: Math.round(y + h / 2),
        enabled: true
      });
    } catch (e3) {}
  }
  return JSON.stringify({ title: title, process: pName, elements: out });
}
`

// InspectUI inspects the macOS accessibility tree via JXA System Events while honoring ExcludeProcesses
// and the exact selected window index encoded in WindowHandle.
func (b *darwinBackend) InspectUI(ctx context.Context, opts UIInspectOptions) ([]UIElement, string, error) {
	maxElems := opts.MaxElements
	if maxElems <= 0 {
		maxElems = 150
	}
	if maxElems > 400 {
		maxElems = 400
	}

	var targetPID uint32
	winIdx := 0
	if opts.WindowHandle != 0 {
		targetPID = uint32(opts.WindowHandle / 1000)
		winIdx = darwinWindowIndexFromHandle(opts.WindowHandle)
	}
	excludeSet := buildExcludedProcessSet(opts.ExcludeProcesses)
	exclNames := sortedExcludedNames(excludeSet)

	raw, err := runJXA(ctx, 10*time.Second, jxaInspectUIScript,
		strconv.FormatUint(uint64(targetPID), 10),
		strconv.Itoa(maxElems),
		strings.Join(exclNames, ","),
		strconv.Itoa(winIdx),
	)
	if err != nil {
		return nil, "", err
	}
	var parsed struct {
		Title    string          `json:"title"`
		Process  string          `json:"process"`
		Excluded bool            `json:"excluded"`
		Elements json.RawMessage `json:"elements"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, "", fmt.Errorf("parse macOS InspectUI JSON: %w", err)
	}
	if parsed.Excluded || isProcessExcludedSet(parsed.Process, excludeSet) {
		return []UIElement{}, "", nil
	}
	elems, err := parseDarwinUIElementsJSON(parsed.Elements, opts.Query, maxElems)
	if err != nil {
		return nil, parsed.Title, err
	}
	return elems, parsed.Title, nil
}

// LaunchApp opens an application, file, folder, or URL via macOS `open`.
func (b *darwinBackend) LaunchApp(ctx context.Context, target, args, workingDir string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("target is required")
	}
	cmdArgs := []string{}
	if strings.Contains(target, "://") || strings.Contains(target, "/") {
		cmdArgs = append(cmdArgs, "--", target)
	} else {
		cmdArgs = append(cmdArgs, "-a", target)
	}
	if strings.TrimSpace(args) != "" {
		cmdArgs = append(cmdArgs, "--args")
		cmdArgs = append(cmdArgs, splitCommandArgs(args)...)
	}
	cmd := exec.CommandContext(ctx, "open", cmdArgs...)
	if strings.TrimSpace(workingDir) != "" {
		cmd.Dir = workingDir
	}
	return cmd.Run()
}

const jxaNotifyScript = `
function run(argv) {
  var app = Application.currentApplication();
  app.includeStandardAdditions = true;
  app.displayNotification(argv[1] || '', { withTitle: argv[0] || 'Harmony MCP' });
  return 'ok';
}
`

// Notify displays a native macOS notification via JXA (strict argv, zero AppleScript injection).
func (b *darwinBackend) Notify(ctx context.Context, title, message string) error {
	if strings.TrimSpace(title) == "" {
		title = "Harmony MCP"
	}
	_, err := runJXA(ctx, 6*time.Second, jxaNotifyScript, title, message)
	return err
}

const jxaMediaScript = `
function run(argv) {
  var action = argv[0];
  var steps = parseInt(argv[1] || '1', 10);
  var app = Application.currentApplication();
  app.includeStandardAdditions = true;
  var cur = app.getVolumeSettings();
  if (action === 'mute') {
    app.setVolume(null, { outputMuted: !cur.outputMuted });
  } else if (action === 'volume_up') {
    app.setVolume(null, { outputVolume: Math.min(100, cur.outputVolume + steps * 6) });
  } else if (action === 'volume_down') {
    app.setVolume(null, { outputVolume: Math.max(0, cur.outputVolume - steps * 6) });
  } else {
    throw new Error('unsupported macOS media action: ' + action);
  }
  return 'ok';
}
`

// MediaControl adjusts macOS system audio volume and mute state via JXA.
func (b *darwinBackend) MediaControl(ctx context.Context, action string, steps int) error {
	if steps <= 0 {
		steps = 1
	}
	if steps > 50 {
		steps = 50
	}
	act := strings.ToLower(strings.TrimSpace(action))
	switch act {
	case "mute", "volume_up", "volume_down":
		_, err := runJXA(ctx, 6*time.Second, jxaMediaScript, act, strconv.Itoa(steps))
		return err
	case "play_pause", "play", "pause", "next", "prev", "previous", "stop":
		return fmt.Errorf("macOS media transport %q requires a media player integration", action)
	default:
		return fmt.Errorf("unsupported media_control action %q", action)
	}
}

const jxaRecycleScript = `
function run(argv) {
  var finder = Application('Finder');
  finder.move(Path(argv[0]), { to: finder.trash });
  return 'ok';
}
`

// RecyclePath moves a file or folder into the macOS Trash via Finder JXA.
func (b *darwinBackend) RecyclePath(ctx context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	_, err = runJXA(ctx, 8*time.Second, jxaRecycleScript, abs)
	return err
}

// PowerAction locks the display or sleeps macOS via pmset.
func (b *darwinBackend) PowerAction(ctx context.Context, action string, _ int) error {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "lock":
		_, err := runDarwinCmd(ctx, 5*time.Second, "", "pmset", "displaysleepnow")
		return err
	case "sleep":
		_, err := runDarwinCmd(ctx, 5*time.Second, "", "pmset", "sleepnow")
		return err
	default:
		return fmt.Errorf("unsupported macOS power action %q (use lock or sleep)", action)
	}
}
