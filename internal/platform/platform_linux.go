//go:build linux

// SPDX-License-Identifier: MIT

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type linuxBackend struct {
	smoothMouse bool
}

// New returns the pure-Go Linux Platform implementation (Wayland + X11 CLI drivers,
// zero CGO, zero shell interpolation).
func New() Platform {
	return &linuxBackend{smoothMouse: true}
}

func (b *linuxBackend) InitDPI() error         { return nil }
func (b *linuxBackend) SetSmoothMouse(en bool) { b.smoothMouse = en }
func (b *linuxBackend) Close() error           { return nil }

func (b *linuxBackend) SystemInfo(_ context.Context) (*SystemInfo, error) {
	return collectUnixSystemInfo(), nil
}

func (b *linuxBackend) ListProcesses(_ context.Context, filter string) ([]ProcessInfo, error) {
	return listProcessesUnix(filter)
}

func (b *linuxBackend) KillProcess(_ context.Context, pid uint32, force bool) error {
	return killUnixProcess(pid, force)
}

func linuxHasWayland() bool {
	return strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
}

func runLinuxCmd(ctx context.Context, timeout time.Duration, stdin string, name string, args ...string) ([]byte, error) {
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

// ClipboardGet reads clipboard text via wl-paste (Wayland) or xclip/xsel (X11).
func (b *linuxBackend) ClipboardGet(ctx context.Context) (string, error) {
	if linuxHasWayland() {
		if _, err := exec.LookPath("wl-paste"); err == nil {
			out, err := runLinuxCmd(ctx, 5*time.Second, "", "wl-paste", "--no-newline")
			if err == nil {
				return string(out), nil
			}
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		out, err := runLinuxCmd(ctx, 5*time.Second, "", "xclip", "-o", "-selection", "clipboard")
		if err == nil {
			return string(out), nil
		}
	}
	if _, err := exec.LookPath("xsel"); err == nil {
		out, err := runLinuxCmd(ctx, 5*time.Second, "", "xsel", "--clipboard", "--output")
		if err == nil {
			return string(out), nil
		}
	}
	if _, err := exec.LookPath("wl-paste"); err == nil {
		out, err := runLinuxCmd(ctx, 5*time.Second, "", "wl-paste", "--no-newline")
		if err == nil {
			return string(out), nil
		}
	}
	return "", errors.New("no Linux clipboard utility found (install wl-clipboard, xclip, or xsel)")
}

// ClipboardSet writes text to the clipboard via stdin into wl-copy (Wayland) or xclip/xsel (X11).
func (b *linuxBackend) ClipboardSet(ctx context.Context, text string) error {
	if linuxHasWayland() {
		if _, err := exec.LookPath("wl-copy"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, text, "wl-copy")
			return err
		}
	}
	if _, err := exec.LookPath("xclip"); err == nil {
		_, err := runLinuxCmd(ctx, 5*time.Second, text, "xclip", "-selection", "clipboard", "-in")
		return err
	}
	if _, err := exec.LookPath("xsel"); err == nil {
		_, err := runLinuxCmd(ctx, 5*time.Second, text, "xsel", "--clipboard", "--input")
		return err
	}
	if _, err := exec.LookPath("wl-copy"); err == nil {
		_, err := runLinuxCmd(ctx, 5*time.Second, text, "wl-copy")
		return err
	}
	return errors.New("no Linux clipboard utility found (install wl-clipboard, xclip, or xsel)")
}

// ListDisplays enumerates connected monitors via xrandr.
func (b *linuxBackend) ListDisplays(ctx context.Context) ([]DisplayInfo, error) {
	if _, err := exec.LookPath("xrandr"); err == nil {
		out, err := runLinuxCmd(ctx, 5*time.Second, "", "xrandr", "--query")
		if err == nil {
			if displays := parseXrandrDisplays(string(out)); len(displays) > 0 {
				return displays, nil
			}
		}
	}
	return nil, errors.New("could not enumerate Linux displays (xrandr unavailable or no active display)")
}

// CaptureScreen captures via grim (Wayland), scrot (X11), or ImageMagick import (X11)
// and processes the frame through the shared vision pipeline (WebP/PNG/JPEG, dHash, SoM).
func (b *linuxBackend) CaptureScreen(ctx context.Context, opts ScreenCaptureOptions) (*ScreenCaptureResult, error) {
	originX, originY := 0, 0
	if opts.WindowHandle != 0 && opts.RegionW == 0 && opts.RegionH == 0 {
		if wins, err := b.ListWindows(ctx, ""); err == nil {
			for _, w := range wins {
				if w.Handle == opts.WindowHandle && w.Width > 0 && w.Height > 0 {
					originX, originY = w.X, w.Y
					break
				}
			}
		}
	} else if opts.RegionW > 0 && opts.RegionH > 0 {
		originX, originY = opts.RegionX, opts.RegionY
	} else if opts.DisplayIndex == -2 {
		// Monitor containing the active foreground window (falling back to primary display 0).
		if displays, err := b.ListDisplays(ctx); err == nil && len(displays) > 0 {
			chosen := displays[0]
			if wins, wErr := b.ListWindows(ctx, ""); wErr == nil {
				for _, w := range wins {
					if w.Active {
						cx, cy := w.X+w.Width/2, w.Y+w.Height/2
						for _, d := range displays {
							if cx >= d.X && cx < d.X+d.Width && cy >= d.Y && cy < d.Y+d.Height {
								chosen = d
								break
							}
						}
						break
					}
				}
			}
			opts.RegionX, opts.RegionY, opts.RegionW, opts.RegionH = chosen.X, chosen.Y, chosen.Width, chosen.Height
			originX, originY = chosen.X, chosen.Y
		}
	} else if opts.DisplayIndex >= 0 {
		if displays, err := b.ListDisplays(ctx); err == nil && len(displays) > 0 {
			if opts.DisplayIndex >= len(displays) {
				return nil, fmt.Errorf("display_index %d out of range (found %d displays)", opts.DisplayIndex, len(displays))
			}
			d := displays[opts.DisplayIndex]
			opts.RegionX, opts.RegionY, opts.RegionW, opts.RegionH = d.X, d.Y, d.Width, d.Height
			originX, originY = d.X, d.Y
		}
	}

	var rgba *image.RGBA
	var err error

	// 1. Wayland: grim
	if linuxHasWayland() {
		if _, lpErr := exec.LookPath("grim"); lpErr == nil {
			args := buildLinuxGrimArgs(opts)
			rawPNG, runErr := runLinuxCmd(ctx, 10*time.Second, "", "grim", args...)
			if runErr == nil {
				rgba, err = decodePNGToRGBA(rawPNG)
				if err == nil {
					return ProcessCapturedFrame(rgba, originX, originY, opts)
				}
			}
		}
	}

	// 2. X11: scrot
	if _, lpErr := exec.LookPath("scrot"); lpErr == nil {
		rgba, err = b.captureLinuxScrot(ctx, opts)
		if err == nil {
			return ProcessCapturedFrame(rgba, originX, originY, opts)
		}
	}

	// 3. X11: ImageMagick import
	if _, lpErr := exec.LookPath("import"); lpErr == nil {
		args := buildLinuxImportArgs(opts)
		rawPNG, runErr := runLinuxCmd(ctx, 10*time.Second, "", "import", args...)
		if runErr == nil {
			rgba, err = decodePNGToRGBA(rawPNG)
			if err == nil {
				return ProcessCapturedFrame(rgba, originX, originY, opts)
			}
		}
	}

	// 4. Non-Wayland fallback: grim if installed
	if !linuxHasWayland() {
		if _, lpErr := exec.LookPath("grim"); lpErr == nil {
			args := buildLinuxGrimArgs(opts)
			rawPNG, runErr := runLinuxCmd(ctx, 10*time.Second, "", "grim", args...)
			if runErr == nil {
				rgba, err = decodePNGToRGBA(rawPNG)
				if err == nil {
					return ProcessCapturedFrame(rgba, originX, originY, opts)
				}
			}
		}
	}

	if err != nil {
		return nil, err
	}
	return nil, errors.New("no Linux screenshot tool found (install grim for Wayland, or scrot / imagemagick import for X11)")
}

func (b *linuxBackend) captureLinuxScrot(ctx context.Context, opts ScreenCaptureOptions) (*image.RGBA, error) {
	tmpFile, err := os.CreateTemp("", "harmony-scrot-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpPath) }()

	args := []string{"--overwrite", tmpPath}
	if _, err := runLinuxCmd(ctx, 10*time.Second, "", "scrot", args...); err != nil {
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
	if opts.WindowHandle != 0 {
		if wins, wErr := b.ListWindows(ctx, ""); wErr == nil {
			for _, w := range wins {
				if w.Handle == opts.WindowHandle && w.Width > 0 && w.Height > 0 {
					rgba = cropRGBA(rgba, w.X, w.Y, w.Width, w.Height)
					break
				}
			}
		}
	} else if opts.RegionW > 0 && opts.RegionH > 0 {
		rgba = cropRGBA(rgba, opts.RegionX, opts.RegionY, opts.RegionW, opts.RegionH)
	}
	return rgba, nil
}

// MouseAction executes mouse operations via xdotool (X11) or ydotool (Wayland) using strict arg arrays.
func (b *linuxBackend) MouseAction(ctx context.Context, req MouseActionRequest) error {
	useXdotool := !linuxHasWayland()
	if useXdotool {
		if _, err := exec.LookPath("xdotool"); err == nil {
			args, err := buildLinuxXdotoolMouseArgs(req)
			if err != nil {
				return err
			}
			_, err = runLinuxCmd(ctx, 8*time.Second, "", "xdotool", args...)
			return err
		}
	}
	if _, err := exec.LookPath("ydotool"); err == nil {
		cmds, err := buildLinuxYdotoolMouseArgs(req)
		if err != nil {
			return err
		}
		for _, args := range cmds {
			if _, err := runLinuxCmd(ctx, 8*time.Second, "", "ydotool", args...); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		args, err := buildLinuxXdotoolMouseArgs(req)
		if err != nil {
			return err
		}
		_, err = runLinuxCmd(ctx, 8*time.Second, "", "xdotool", args...)
		return err
	}
	return errors.New("no Linux input automation tool found (install xdotool for X11 or ydotool for Wayland)")
}

// KeyboardAction executes typing and key combos via xdotool or ydotool with strict arg arrays.
func (b *linuxBackend) KeyboardAction(ctx context.Context, req KeyboardActionRequest) error {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if !linuxHasWayland() {
		if _, err := exec.LookPath("xdotool"); err == nil {
			return linuxKeyboardXdotool(ctx, act, req)
		}
	}
	if _, err := exec.LookPath("ydotool"); err == nil {
		return linuxKeyboardYdotool(ctx, act, req)
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		return linuxKeyboardXdotool(ctx, act, req)
	}
	return errors.New("no Linux keyboard automation tool found (install xdotool or ydotool)")
}

func linuxKeyboardXdotool(ctx context.Context, act string, req KeyboardActionRequest) error {
	switch act {
	case "type_text":
		if req.Text == "" {
			return nil
		}
		_, err := runLinuxCmd(ctx, 15*time.Second, "", "xdotool", "type", "--clearmodifiers", "--delay", "8", "--", req.Text)
		return err
	case "key_press":
		ks, err := mapLinuxX11Key(req.Key)
		if err != nil {
			return err
		}
		_, err = runLinuxCmd(ctx, 8*time.Second, "", "xdotool", "key", "--clearmodifiers", "--", ks)
		return err
	case "key_down":
		ks, err := mapLinuxX11Key(req.Key)
		if err != nil {
			return err
		}
		_, err = runLinuxCmd(ctx, 8*time.Second, "", "xdotool", "keydown", "--", ks)
		return err
	case "key_up":
		ks, err := mapLinuxX11Key(req.Key)
		if err != nil {
			return err
		}
		_, err = runLinuxCmd(ctx, 8*time.Second, "", "xdotool", "keyup", "--", ks)
		return err
	case "key_combo":
		if len(req.Keys) == 0 {
			return errors.New("keys list is required for key_combo")
		}
		mapped := make([]string, 0, len(req.Keys))
		for _, k := range req.Keys {
			ks, err := mapLinuxX11Key(k)
			if err != nil {
				return err
			}
			mapped = append(mapped, ks)
		}
		_, err := runLinuxCmd(ctx, 8*time.Second, "", "xdotool", "key", "--clearmodifiers", "--", strings.Join(mapped, "+"))
		return err
	default:
		return fmt.Errorf("unsupported keyboard action %q", req.Action)
	}
}

func linuxKeyboardYdotool(ctx context.Context, act string, req KeyboardActionRequest) error {
	switch act {
	case "type_text":
		if req.Text == "" {
			return nil
		}
		_, err := runLinuxCmd(ctx, 15*time.Second, "", "ydotool", "type", "--", req.Text)
		return err
	case "key_press":
		code, err := mapLinuxYdotoolKey(req.Key)
		if err != nil {
			return err
		}
		_, err = runLinuxCmd(ctx, 8*time.Second, "", "ydotool", "key", fmt.Sprintf("%d:1", code), fmt.Sprintf("%d:0", code))
		return err
	case "key_down":
		code, err := mapLinuxYdotoolKey(req.Key)
		if err != nil {
			return err
		}
		_, err = runLinuxCmd(ctx, 8*time.Second, "", "ydotool", "key", fmt.Sprintf("%d:1", code))
		return err
	case "key_up":
		code, err := mapLinuxYdotoolKey(req.Key)
		if err != nil {
			return err
		}
		_, err = runLinuxCmd(ctx, 8*time.Second, "", "ydotool", "key", fmt.Sprintf("%d:0", code))
		return err
	case "key_combo":
		if len(req.Keys) == 0 {
			return errors.New("keys list is required for key_combo")
		}
		codes := make([]int, 0, len(req.Keys))
		for _, k := range req.Keys {
			code, err := mapLinuxYdotoolKey(k)
			if err != nil {
				return err
			}
			codes = append(codes, code)
		}
		args := make([]string, 0, 1+len(codes)*2)
		args = append(args, "key")
		for _, c := range codes {
			args = append(args, fmt.Sprintf("%d:1", c))
		}
		for i := len(codes) - 1; i >= 0; i-- {
			args = append(args, fmt.Sprintf("%d:0", codes[i]))
		}
		_, err := runLinuxCmd(ctx, 8*time.Second, "", "ydotool", args...)
		return err
	default:
		return fmt.Errorf("unsupported keyboard action %q", req.Action)
	}
}

func linuxProcNameByPID(pid uint32) string {
	if pid == 0 {
		return ""
	}
	if raw, err := os.ReadFile(filepath.Join("/proc", strconv.FormatUint(uint64(pid), 10), "comm")); err == nil {
		return strings.TrimSpace(string(raw))
	}
	return ""
}

func (b *linuxBackend) listWindowsFiltered(ctx context.Context, filter string, exclude []string) ([]WindowInfo, error) {
	var activeID uint64
	if _, err := exec.LookPath("xdotool"); err == nil {
		if out, err := runLinuxCmd(ctx, 3*time.Second, "", "xdotool", "getactivewindow"); err == nil {
			activeID, _ = strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
		}
	}

	if _, err := exec.LookPath("wmctrl"); err == nil {
		out, err := runLinuxCmd(ctx, 5*time.Second, "", "wmctrl", "-l", "-p", "-G")
		if err == nil {
			return parseWmctrlWindows(string(out), activeID, linuxProcNameByPID, filter, exclude), nil
		}
	}

	if _, err := exec.LookPath("xdotool"); err == nil {
		out, err := runLinuxCmd(ctx, 5*time.Second, "", "xdotool", "search", "--onlyvisible", "--name", ".")
		if err != nil {
			return []WindowInfo{}, nil
		}
		var all []WindowInfo
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			idStr := strings.TrimSpace(line)
			if idStr == "" {
				continue
			}
			handle, err := strconv.ParseUint(idStr, 10, 64)
			if err != nil || handle == 0 {
				continue
			}
			titleBytes, err := runLinuxCmd(ctx, 2*time.Second, "", "xdotool", "getwindowname", idStr)
			if err != nil {
				continue
			}
			title := strings.TrimSpace(string(titleBytes))
			if title == "" {
				continue
			}
			var pid uint32
			if pidBytes, err := runLinuxCmd(ctx, 2*time.Second, "", "xdotool", "getwindowpid", idStr); err == nil {
				if p, err := strconv.ParseUint(strings.TrimSpace(string(pidBytes)), 10, 32); err == nil {
					pid = uint32(p)
				}
			}
			var x, y, w, h int
			if geomBytes, err := runLinuxCmd(ctx, 2*time.Second, "", "xdotool", "getwindowgeometry", "--shell", idStr); err == nil {
				x, y, w, h = parseXdotoolGeometry(string(geomBytes))
			}
			all = append(all, WindowInfo{
				Handle:  handle,
				Title:   title,
				Process: linuxProcNameByPID(pid),
				PID:     pid,
				X:       x,
				Y:       y,
				Width:   w,
				Height:  h,
				Active:  activeID != 0 && handle == activeID,
			})
		}
		return filterWindows(all, filter, exclude), nil
	}

	return nil, errors.New("no Linux window listing utility found (install wmctrl or xdotool)")
}

// ListWindows lists visible desktop windows via wmctrl or xdotool.
func (b *linuxBackend) ListWindows(ctx context.Context, filter string) ([]WindowInfo, error) {
	return b.listWindowsFiltered(ctx, filter, nil)
}

// ManageWindow focuses, minimizes, maximizes, restores, moves/resizes, or closes a window via xdotool/wmctrl.
func (b *linuxBackend) ManageWindow(ctx context.Context, req WindowManageRequest) (*WindowInfo, error) {
	handle := req.Handle
	if handle == 0 && strings.TrimSpace(req.TitleContains) != "" {
		wins, err := b.ListWindows(ctx, req.TitleContains)
		if err != nil {
			return nil, err
		}
		if len(wins) == 0 {
			return nil, fmt.Errorf("no window found matching %q", req.TitleContains)
		}
		handle = wins[0].Handle
	}
	if handle == 0 {
		return nil, errors.New("either handle or title_contains is required")
	}

	idDec := strconv.FormatUint(handle, 10)
	idHex := fmt.Sprintf("0x%08x", handle)
	act := strings.ToLower(strings.TrimSpace(req.Action))

	switch act {
	case "focus":
		if _, err := exec.LookPath("xdotool"); err == nil {
			if _, err := runLinuxCmd(ctx, 5*time.Second, "", "xdotool", "windowactivate", "--sync", idDec); err != nil {
				return nil, err
			}
		} else if _, err := exec.LookPath("wmctrl"); err == nil {
			if _, err := runLinuxCmd(ctx, 5*time.Second, "", "wmctrl", "-i", "-a", idHex); err != nil {
				return nil, err
			}
		} else {
			return nil, errors.New("xdotool or wmctrl is required for window_manage")
		}
	case "minimize":
		if _, err := runLinuxCmd(ctx, 5*time.Second, "", "xdotool", "windowminimize", "--sync", idDec); err != nil {
			return nil, err
		}
	case "maximize":
		if _, err := exec.LookPath("wmctrl"); err == nil {
			if _, err := runLinuxCmd(ctx, 5*time.Second, "", "wmctrl", "-i", "-r", idHex, "-b", "add,maximized_vert,maximized_horz"); err != nil {
				return nil, err
			}
		} else {
			return nil, errors.New("wmctrl is required to maximize windows on Linux")
		}
	case "restore":
		if _, err := exec.LookPath("wmctrl"); err == nil {
			if _, err := runLinuxCmd(ctx, 5*time.Second, "", "wmctrl", "-i", "-r", idHex, "-b", "remove,maximized_vert,maximized_horz"); err != nil {
				return nil, err
			}
		} else {
			if _, err := runLinuxCmd(ctx, 5*time.Second, "", "xdotool", "windowmap", idDec); err != nil {
				return nil, err
			}
		}
	case "close":
		if _, err := exec.LookPath("xdotool"); err == nil {
			if _, err := runLinuxCmd(ctx, 5*time.Second, "", "xdotool", "windowclose", idDec); err != nil {
				return nil, err
			}
		} else if _, err := exec.LookPath("wmctrl"); err == nil {
			if _, err := runLinuxCmd(ctx, 5*time.Second, "", "wmctrl", "-i", "-c", idHex); err != nil {
				return nil, err
			}
		} else {
			return nil, errors.New("xdotool or wmctrl is required for window_manage")
		}
	case "move_resize":
		if req.Width <= 0 || req.Height <= 0 {
			return nil, errors.New("width and height must be > 0 for move_resize")
		}
		if _, err := runLinuxCmd(ctx, 5*time.Second, "", "xdotool",
			"windowmove", "--sync", idDec, strconv.Itoa(req.X), strconv.Itoa(req.Y),
			"windowsize", "--sync", idDec, strconv.Itoa(req.Width), strconv.Itoa(req.Height),
		); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported window action %q", req.Action)
	}

	if wins, err := b.ListWindows(ctx, ""); err == nil {
		for _, w := range wins {
			if w.Handle == handle {
				cp := w
				return &cp, nil
			}
		}
	}
	return &WindowInfo{Handle: handle}, nil
}

// InspectUI returns non-excluded visible window bounds as top-level UI elements,
// honoring ExcludeProcesses, WindowHandle, Query, and MaxElements cleanly without panicking.
func (b *linuxBackend) InspectUI(ctx context.Context, opts UIInspectOptions) ([]UIElement, string, error) {
	allWins, err := b.ListWindows(ctx, "")
	if err != nil {
		return nil, "", err
	}
	excludeSet := buildExcludedProcessSet(opts.ExcludeProcesses)

	if opts.WindowHandle != 0 {
		for _, w := range allWins {
			if w.Handle == opts.WindowHandle {
				if isProcessExcludedSet(w.Process, excludeSet) {
					return []UIElement{}, "", nil
				}
				return windowsToUIElements([]WindowInfo{w}, opts.Query, opts.MaxElements), w.Title, nil
			}
		}
	}

	filtered := make([]WindowInfo, 0, len(allWins))
	activeTitle := ""
	for _, w := range allWins {
		if isProcessExcludedSet(w.Process, excludeSet) {
			if w.Active {
				// Active foreground window is excluded -> return empty, matching Windows behavior.
				return []UIElement{}, "", nil
			}
			continue
		}
		if w.Active && activeTitle == "" {
			activeTitle = w.Title
		}
		filtered = append(filtered, w)
	}
	if activeTitle == "" && len(filtered) > 0 {
		activeTitle = filtered[0].Title
	}
	return windowsToUIElements(filtered, opts.Query, opts.MaxElements), activeTitle, nil
}

func windowsToUIElements(wins []WindowInfo, query string, maxElements int) []UIElement {
	if maxElements <= 0 {
		maxElements = 150
	}
	qLow := strings.ToLower(strings.TrimSpace(query))
	out := make([]UIElement, 0, len(wins))
	for _, w := range wins {
		if w.Width <= 1 || w.Height <= 1 {
			continue
		}
		if qLow != "" && !strings.Contains(strings.ToLower(w.Title), qLow) && !strings.Contains(strings.ToLower(w.Process), qLow) {
			continue
		}
		out = append(out, UIElement{
			Name:         w.Title,
			ControlType:  "Window",
			AutomationID: w.Process,
			X:            w.X,
			Y:            w.Y,
			Width:        w.Width,
			Height:       w.Height,
			CenterX:      w.X + w.Width/2,
			CenterY:      w.Y + w.Height/2,
			Enabled:      true,
		})
		if len(out) >= maxElements {
			break
		}
	}
	return out
}

// LaunchApp launches a desktop target or URL via xdg-open or direct executable invocation,
// detached from the request context so the spawned app is never SIGKILLed on tool return,
// and reaps the child asynchronously to prevent zombie processes.
func (b *linuxBackend) LaunchApp(_ context.Context, target, args, workingDir string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("target is required")
	}
	var cmd *exec.Cmd
	if strings.TrimSpace(args) == "" {
		if _, err := exec.LookPath("xdg-open"); err == nil && (strings.Contains(target, "://") || strings.Contains(target, "/")) {
			cmd = exec.Command("xdg-open", "--", target)
		} else {
			cmd = exec.Command(target)
		}
	} else {
		cmd = exec.Command(target, splitCommandArgs(args)...)
	}
	if strings.TrimSpace(workingDir) != "" {
		cmd.Dir = workingDir
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

// Notify displays a desktop notification via notify-send.
func (b *linuxBackend) Notify(ctx context.Context, title, message string) error {
	if strings.TrimSpace(title) == "" {
		title = "Harmony MCP"
	}
	_, err := runLinuxCmd(ctx, 5*time.Second, "", "notify-send", "--", title, message)
	return err
}

// MediaControl adjusts volume or playback via pactl/playerctl/xdotool.
func (b *linuxBackend) MediaControl(ctx context.Context, action string, steps int) error {
	if steps <= 0 {
		steps = 1
	}
	if steps > 50 {
		steps = 50
	}
	act := strings.ToLower(strings.TrimSpace(action))
	switch act {
	case "play_pause", "play", "pause":
		if _, err := exec.LookPath("playerctl"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, "", "playerctl", "play-pause")
			return err
		}
		return b.KeyboardAction(ctx, KeyboardActionRequest{Action: "key_press", Key: "media_play_pause"})
	case "next":
		if _, err := exec.LookPath("playerctl"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, "", "playerctl", "next")
			return err
		}
		return b.KeyboardAction(ctx, KeyboardActionRequest{Action: "key_press", Key: "media_next"})
	case "prev", "previous":
		if _, err := exec.LookPath("playerctl"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, "", "playerctl", "previous")
			return err
		}
		return b.KeyboardAction(ctx, KeyboardActionRequest{Action: "key_press", Key: "media_prev"})
	case "stop":
		if _, err := exec.LookPath("playerctl"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, "", "playerctl", "stop")
			return err
		}
		return b.KeyboardAction(ctx, KeyboardActionRequest{Action: "key_press", Key: "media_stop"})
	case "mute":
		if _, err := exec.LookPath("pactl"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, "", "pactl", "set-sink-mute", "@DEFAULT_SINK@", "toggle")
			return err
		}
		return b.KeyboardAction(ctx, KeyboardActionRequest{Action: "key_press", Key: "volume_mute"})
	case "volume_up":
		if _, err := exec.LookPath("pactl"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, "", "pactl", "set-sink-volume", "@DEFAULT_SINK@", fmt.Sprintf("+%d%%", steps*2))
			return err
		}
		for i := 0; i < steps; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := b.KeyboardAction(ctx, KeyboardActionRequest{Action: "key_press", Key: "volume_up"}); err != nil {
				return err
			}
		}
		return nil
	case "volume_down":
		if _, err := exec.LookPath("pactl"); err == nil {
			_, err := runLinuxCmd(ctx, 5*time.Second, "", "pactl", "set-sink-volume", "@DEFAULT_SINK@", fmt.Sprintf("-%d%%", steps*2))
			return err
		}
		for i := 0; i < steps; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := b.KeyboardAction(ctx, KeyboardActionRequest{Action: "key_press", Key: "volume_down"}); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported media_control action %q", action)
	}
}

// RecyclePath moves a path to the desktop trash via gio trash.
func (b *linuxBackend) RecyclePath(ctx context.Context, path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := exec.LookPath("gio"); err == nil {
		_, err := runLinuxCmd(ctx, 8*time.Second, "", "gio", "trash", "--", abs)
		return err
	}
	return errors.New("gio trash not available on this Linux host")
}

// PowerAction locks the session, suspends, or adjusts display brightness.
func (b *linuxBackend) PowerAction(ctx context.Context, action string, brightness int) error {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "lock":
		_, err := runLinuxCmd(ctx, 5*time.Second, "", "loginctl", "lock-session")
		return err
	case "sleep":
		_, err := runLinuxCmd(ctx, 5*time.Second, "", "systemctl", "suspend")
		return err
	case "brightness":
		if brightness < 0 || brightness > 100 {
			return errors.New("brightness must be between 0 and 100")
		}
		_, err := runLinuxCmd(ctx, 5*time.Second, "", "brightnessctl", "set", fmt.Sprintf("%d%%", brightness))
		return err
	default:
		return fmt.Errorf("unsupported power action %q (use lock, sleep, or brightness)", action)
	}
}
