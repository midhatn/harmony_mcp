// SPDX-License-Identifier: MIT

package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var xrandrConnectedRE = regexp.MustCompile(`^(\S+)\s+connected\s+(primary\s+)?(\d+)x(\d+)\+(-?\d+)\+(-?\d+)`)

// parseXrandrDisplays parses `xrandr --query` stdout into DisplayInfo records.
func parseXrandrDisplays(output string) []DisplayInfo {
	var displays []DisplayInfo
	for _, line := range strings.Split(output, "\n") {
		m := xrandrConnectedRE.FindStringSubmatch(strings.TrimSpace(line))
		if len(m) != 7 {
			continue
		}
		w, _ := strconv.Atoi(m[3])
		h, _ := strconv.Atoi(m[4])
		x, _ := strconv.Atoi(m[5])
		y, _ := strconv.Atoi(m[6])
		if w <= 0 || h <= 0 {
			continue
		}
		displays = append(displays, DisplayInfo{
			Index:       len(displays),
			Name:        m[1],
			Primary:     strings.TrimSpace(m[2]) == "primary",
			X:           x,
			Y:           y,
			Width:       w,
			Height:      h,
			ScaleFactor: 1.0,
		})
	}
	// Guarantee primary monitor is Index 0 when present.
	for i := range displays {
		if displays[i].Primary && i != 0 {
			displays[0], displays[i] = displays[i], displays[0]
			break
		}
	}
	for i := range displays {
		displays[i].Index = i
	}
	return displays
}

// parseWmctrlWindows parses `wmctrl -l -p -G` output and applies substring & ExcludeProcesses filters.
// Format per line: <hex_id> <desktop> <pid> <x> <y> <w> <h> <host> <title...>
func parseWmctrlWindows(output string, activeID uint64, procNameByPID func(uint32) string, filter string, exclude []string) []WindowInfo {
	filterLow := strings.ToLower(strings.TrimSpace(filter))
	excludeSet := buildExcludedProcessSet(exclude)

	var out []WindowInfo
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		idStr := strings.TrimPrefix(strings.ToLower(fields[0]), "0x")
		handle, err := strconv.ParseUint(idStr, 16, 64)
		if err != nil {
			continue
		}
		pid64, _ := strconv.ParseUint(fields[2], 10, 32)
		x, _ := strconv.Atoi(fields[3])
		y, _ := strconv.Atoi(fields[4])
		w, _ := strconv.Atoi(fields[5])
		h, _ := strconv.Atoi(fields[6])

		// Preserve multi-space titles by finding the 8th whitespace-delimited field boundary.
		title := extractWmctrlTitle(line, 8)
		if title == "" {
			continue
		}
		procName := ""
		if procNameByPID != nil && pid64 > 0 {
			procName = procNameByPID(uint32(pid64))
		}
		if isProcessExcludedSet(procName, excludeSet) {
			continue
		}
		if filterLow != "" {
			if !strings.Contains(strings.ToLower(title), filterLow) &&
				!strings.Contains(strings.ToLower(procName), filterLow) {
				continue
			}
		}
		out = append(out, WindowInfo{
			Handle:  handle,
			Title:   title,
			Process: procName,
			PID:     uint32(pid64),
			X:       x,
			Y:       y,
			Width:   w,
			Height:  h,
			Active:  activeID != 0 && handle == activeID,
		})
	}
	return out
}

func extractWmctrlTitle(line string, skipFields int) string {
	i := 0
	n := len(line)
	for f := 0; f < skipFields && i < n; f++ {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		for i < n && line[i] != ' ' && line[i] != '\t' {
			i++
		}
	}
	return strings.TrimSpace(line[i:])
}

// parseXdotoolGeometry parses `xdotool getwindowgeometry --shell <id>` output.
func parseXdotoolGeometry(output string) (x, y, w, h int) {
	for _, line := range strings.Split(output, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(k)) {
		case "X":
			x = n
		case "Y":
			y = n
		case "WIDTH":
			w = n
		case "HEIGHT":
			h = n
		}
	}
	return x, y, w, h
}

// buildLinuxGrimArgs constructs a strict, injection-free argument array for Wayland `grim`.
func buildLinuxGrimArgs(opts ScreenCaptureOptions) []string {
	args := make([]string, 0, 5)
	if opts.RegionW > 0 && opts.RegionH > 0 {
		geom := fmt.Sprintf("%d,%d %dx%d", opts.RegionX, opts.RegionY, opts.RegionW, opts.RegionH)
		args = append(args, "-g", geom)
	}
	args = append(args, "-t", "png", "-")
	return args
}

// buildLinuxImportArgs constructs a strict, injection-free argument array for ImageMagick `import`.
func buildLinuxImportArgs(opts ScreenCaptureOptions) []string {
	args := []string{"-window"}
	if opts.WindowHandle != 0 {
		args = append(args, fmt.Sprintf("0x%x", opts.WindowHandle))
	} else {
		args = append(args, "root")
	}
	if opts.RegionW > 0 && opts.RegionH > 0 {
		geom := fmt.Sprintf("%dx%d+%d+%d", opts.RegionW, opts.RegionH, opts.RegionX, opts.RegionY)
		args = append(args, "-crop", geom, "+repage")
	}
	args = append(args, "png:-")
	return args
}

// buildLinuxXdotoolMouseArgs constructs a strict arg array for `xdotool`.
func buildLinuxXdotoolMouseArgs(req MouseActionRequest) ([]string, error) {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	xStr := strconv.Itoa(req.X)
	yStr := strconv.Itoa(req.Y)
	btn := xdotoolButtonNumber(req.Button)

	switch act {
	case "move":
		return []string{"mousemove", "--sync", "--", xStr, yStr}, nil
	case "click":
		return []string{"mousemove", "--sync", "--", xStr, yStr, "click", "1"}, nil
	case "double_click":
		return []string{"mousemove", "--sync", "--", xStr, yStr, "click", "--repeat", "2", "--delay", "45", "1"}, nil
	case "right_click":
		return []string{"mousemove", "--sync", "--", xStr, yStr, "click", "3"}, nil
	case "middle_click":
		return []string{"mousemove", "--sync", "--", xStr, yStr, "click", "2"}, nil
	case "down":
		return []string{"mousemove", "--sync", "--", xStr, yStr, "mousedown", btn}, nil
	case "up":
		return []string{"mousemove", "--sync", "--", xStr, yStr, "mouseup", btn}, nil
	case "drag":
		return []string{
			"mousemove", "--sync", "--", xStr, yStr,
			"mousedown", btn,
			"mousemove", "--sync", "--", strconv.Itoa(req.EndX), strconv.Itoa(req.EndY),
			"mouseup", btn,
		}, nil
	case "scroll":
		delta := req.Delta
		if delta == 0 {
			delta = -3
		}
		scrollBtn := "5" // down
		count := -delta
		if delta > 0 {
			scrollBtn = "4" // up
			count = delta
		}
		if count > 50 {
			count = 50
		}
		var args []string
		if req.X != 0 || req.Y != 0 {
			args = append(args, "mousemove", "--sync", "--", xStr, yStr)
		}
		args = append(args, "click", "--repeat", strconv.Itoa(count), scrollBtn)
		return args, nil
	default:
		return nil, fmt.Errorf("unsupported mouse action %q", req.Action)
	}
}

func xdotoolButtonNumber(button string) string {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "right":
		return "3"
	case "middle":
		return "2"
	default:
		return "1"
	}
}

// buildLinuxYdotoolMouseArgs constructs ordered strict arg arrays for Wayland `ydotool`.
func buildLinuxYdotoolMouseArgs(req MouseActionRequest) ([][]string, error) {
	act := strings.ToLower(strings.TrimSpace(req.Action))
	xStr := strconv.Itoa(req.X)
	yStr := strconv.Itoa(req.Y)
	btnCode := ydotoolButtonCode(req.Button)

	moveCmd := []string{"mousemove", "--absolute", "-x", xStr, "-y", yStr}
	switch act {
	case "move":
		return [][]string{moveCmd}, nil
	case "click":
		return [][]string{moveCmd, {"click", "0xC0"}}, nil
	case "double_click":
		return [][]string{moveCmd, {"click", "--repeat", "2", "--next-delay", "45", "0xC0"}}, nil
	case "right_click":
		return [][]string{moveCmd, {"click", "0xC1"}}, nil
	case "middle_click":
		return [][]string{moveCmd, {"click", "0xC2"}}, nil
	case "down":
		return [][]string{moveCmd, {"click", fmt.Sprintf("0x%02X", 0x40|btnCode)}}, nil
	case "up":
		return [][]string{moveCmd, {"click", fmt.Sprintf("0x%02X", 0x80|btnCode)}}, nil
	case "drag":
		return [][]string{
			moveCmd,
			{"click", fmt.Sprintf("0x%02X", 0x40|btnCode)},
			{"mousemove", "--absolute", "-x", strconv.Itoa(req.EndX), "-y", strconv.Itoa(req.EndY)},
			{"click", fmt.Sprintf("0x%02X", 0x80|btnCode)},
		}, nil
	case "scroll":
		delta := req.Delta
		if delta == 0 {
			delta = -3
		}
		var cmds [][]string
		if req.X != 0 || req.Y != 0 {
			cmds = append(cmds, moveCmd)
		}
		cmds = append(cmds, []string{"mousemove", "-w", "--", "0", strconv.Itoa(delta)})
		return cmds, nil
	default:
		return nil, fmt.Errorf("unsupported mouse action %q", req.Action)
	}
}

func ydotoolButtonCode(button string) int {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "right":
		return 1
	case "middle":
		return 2
	default:
		return 0
	}
}

// mapLinuxX11Key maps a normalized Harmony key name to an allowlisted X11 keysym for xdotool.
func mapLinuxX11Key(raw string) (string, error) {
	if raw == " " {
		return "space", nil
	}
	k := strings.ToLower(strings.TrimSpace(raw))
	if len(k) == 1 {
		c := k[0]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			return k, nil
		}
	}
	switch k {
	case "ctrl", "control", "lctrl":
		return "Control_L", nil
	case "rctrl":
		return "Control_R", nil
	case "shift", "lshift":
		return "Shift_L", nil
	case "rshift":
		return "Shift_R", nil
	case "alt", "lalt", "option":
		return "Alt_L", nil
	case "ralt":
		return "Alt_R", nil
	case "win", "lwin", "meta", "super", "cmd", "command":
		return "Super_L", nil
	case "rwin":
		return "Super_R", nil
	case "enter", "return":
		return "Return", nil
	case "tab":
		return "Tab", nil
	case "esc", "escape":
		return "Escape", nil
	case "space", "spacebar", " ":
		return "space", nil
	case "backspace", "bksp", "bs":
		return "BackSpace", nil
	case "delete", "del":
		return "Delete", nil
	case "insert", "ins":
		return "Insert", nil
	case "home":
		return "Home", nil
	case "end":
		return "End", nil
	case "pageup", "pgup":
		return "Prior", nil
	case "pagedown", "pgdn":
		return "Next", nil
	case "up":
		return "Up", nil
	case "down":
		return "Down", nil
	case "left":
		return "Left", nil
	case "right":
		return "Right", nil
	case "printscreen", "prtsc", "prtscn", "print":
		return "Print", nil
	case "menu", "apps":
		return "Menu", nil
	case "capslock":
		return "Caps_Lock", nil
	case "f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f11", "f12":
		return "F" + k[1:], nil
	case "volume_mute", "mute":
		return "XF86AudioMute", nil
	case "volume_down":
		return "XF86AudioLowerVolume", nil
	case "volume_up":
		return "XF86AudioRaiseVolume", nil
	case "media_next", "next":
		return "XF86AudioNext", nil
	case "media_prev", "prev":
		return "XF86AudioPrev", nil
	case "media_stop", "stop":
		return "XF86AudioStop", nil
	case "media_play_pause", "play_pause":
		return "XF86AudioPlay", nil
	case "-", "minus", "subtract", "dash":
		return "minus", nil
	case "=", "equal", "equals":
		return "equal", nil
	case "+", "plus", "add":
		return "plus", nil
	case "[", "lbracket":
		return "bracketleft", nil
	case "]", "rbracket":
		return "bracketright", nil
	case "\\", "backslash":
		return "backslash", nil
	case ";", "semicolon":
		return "semicolon", nil
	case "'", "quote":
		return "apostrophe", nil
	case ",", "comma":
		return "comma", nil
	case ".", "period":
		return "period", nil
	case "/", "slash":
		return "slash", nil
	case "`", "backtick":
		return "grave", nil
	default:
		return "", fmt.Errorf("unknown Linux X11 key %q", raw)
	}
}

// linuxEvdevKeys maps normalized key names to Linux input-event-codes.h keycodes for ydotool.
var linuxEvdevKeys = map[string]int{
	"esc": 1, "escape": 1,
	"1": 2, "2": 3, "3": 4, "4": 5, "5": 6, "6": 7, "7": 8, "8": 9, "9": 10, "0": 11,
	"-": 12, "minus": 12, "subtract": 12, "dash": 12, "underscore": 12,
	"=": 13, "equal": 13, "equals": 13,
	"backspace": 14, "bksp": 14, "bs": 14, "tab": 15,
	"q": 16, "w": 17, "e": 18, "r": 19, "t": 20, "y": 21, "u": 22, "i": 23, "o": 24, "p": 25,
	"[": 26, "lbracket": 26, "]": 27, "rbracket": 27,
	"enter": 28, "return": 28,
	"ctrl": 29, "control": 29, "lctrl": 29,
	"a": 30, "s": 31, "d": 32, "f": 33, "g": 34, "h": 35, "j": 36, "k": 37, "l": 38,
	";": 39, "semicolon": 39, "'": 40, "quote": 40, "`": 41, "backtick": 41,
	"shift": 42, "lshift": 42, "\\": 43, "backslash": 43,
	"z": 44, "x": 45, "c": 46, "v": 47, "b": 48, "n": 49, "m": 50,
	",": 51, "comma": 51, ".": 52, "period": 52, "/": 53, "slash": 53,
	"rshift": 54, "alt": 56, "lalt": 56, "option": 56,
	"space": 57, "spacebar": 57, " ": 57, "capslock": 58,
	"f1": 59, "f2": 60, "f3": 61, "f4": 62, "f5": 63, "f6": 64, "f7": 65, "f8": 66, "f9": 67, "f10": 68,
	"+": 78, "plus": 78, "add": 78,
	"f11": 87, "f12": 88,
	"rctrl": 97, "printscreen": 99, "prtsc": 99, "prtscn": 99, "print": 99, "ralt": 100,
	"home": 102, "up": 103, "pageup": 104, "pgup": 104,
	"left": 105, "right": 106, "end": 107, "down": 108, "pagedown": 109, "pgdn": 109,
	"insert": 110, "ins": 110, "delete": 111, "del": 111,
	"volume_mute": 113, "mute": 113,
	"volume_down": 114,
	"volume_up":   115,
	"win":         125, "lwin": 125, "meta": 125, "super": 125, "cmd": 125, "command": 125,
	"rwin": 126, "menu": 127, "apps": 127,
	"media_next": 163, "next": 163,
	"media_play_pause": 164, "play_pause": 164,
	"media_prev": 165, "prev": 165,
	"media_stop": 166, "stop": 166,
}

// mapLinuxYdotoolKey maps a Harmony key name to its Linux evdev keycode for ydotool.
func mapLinuxYdotoolKey(raw string) (int, error) {
	if raw == " " {
		return 57, nil
	}
	k := strings.ToLower(strings.TrimSpace(raw))
	if code, ok := linuxEvdevKeys[k]; ok {
		return code, nil
	}
	return 0, fmt.Errorf("unknown Linux evdev key %q", raw)
}

// buildDarwinScreencaptureArgs constructs a strict arg array for macOS `screencapture`.
func buildDarwinScreencaptureArgs(opts ScreenCaptureOptions, outPath string) []string {
	args := []string{"-x", "-t", "png"}
	if opts.RegionW > 0 && opts.RegionH > 0 {
		args = append(args, "-R", fmt.Sprintf("%d,%d,%d,%d", opts.RegionX, opts.RegionY, opts.RegionW, opts.RegionH))
	} else if opts.WindowHandle != 0 {
		args = append(args, "-l", strconv.FormatUint(opts.WindowHandle, 10))
	} else if opts.DisplayIndex > 0 {
		args = append(args, "-D", strconv.Itoa(opts.DisplayIndex+1))
	}
	args = append(args, outPath)
	return args
}

// parseDarwinDisplaysJSON parses JXA NSScreen JSON output into DisplayInfo slices.
func parseDarwinDisplaysJSON(raw []byte) ([]DisplayInfo, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, errors.New("empty display output from osascript")
	}
	var list []DisplayInfo
	if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
		return nil, fmt.Errorf("parse macOS displays JSON: %w", err)
	}
	for i := range list {
		if list[i].Primary && i != 0 {
			list[0], list[i] = list[i], list[0]
			break
		}
	}
	for i := range list {
		list[i].Index = i
		if list[i].ScaleFactor <= 0 {
			list[i].ScaleFactor = 1.0
		}
	}
	return list, nil
}

// parseDarwinWindowsJSON parses JXA window list JSON and applies substring + ExcludeProcesses filters.
func parseDarwinWindowsJSON(raw []byte, filter string, exclude []string) ([]WindowInfo, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "[]" {
		return []WindowInfo{}, nil
	}
	var all []WindowInfo
	if err := json.Unmarshal([]byte(trimmed), &all); err != nil {
		return nil, fmt.Errorf("parse macOS windows JSON: %w", err)
	}
	return filterWindows(all, filter, exclude), nil
}

// parseDarwinUIElementsJSON parses JXA accessibility elements JSON and applies query/max limits.
func parseDarwinUIElementsJSON(raw []byte, query string, maxElements int) ([]UIElement, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "[]" {
		return []UIElement{}, nil
	}
	var all []UIElement
	if err := json.Unmarshal([]byte(trimmed), &all); err != nil {
		return nil, fmt.Errorf("parse macOS UI elements JSON: %w", err)
	}
	qLow := strings.ToLower(strings.TrimSpace(query))
	out := make([]UIElement, 0, len(all))
	for _, el := range all {
		if el.Width <= 1 || el.Height <= 1 {
			continue
		}
		if el.CenterX == 0 && el.CenterY == 0 {
			el.CenterX = el.X + el.Width/2
			el.CenterY = el.Y + el.Height/2
		}
		if qLow != "" {
			if !strings.Contains(strings.ToLower(el.Name), qLow) &&
				!strings.Contains(strings.ToLower(el.AutomationID), qLow) {
				continue
			}
		}
		out = append(out, el)
		if maxElements > 0 && len(out) >= maxElements {
			break
		}
	}
	return out, nil
}

func filterWindows(wins []WindowInfo, filter string, exclude []string) []WindowInfo {
	filterLow := strings.ToLower(strings.TrimSpace(filter))
	excludeSet := buildExcludedProcessSet(exclude)
	out := make([]WindowInfo, 0, len(wins))
	for _, w := range wins {
		if isProcessExcludedSet(w.Process, excludeSet) {
			continue
		}
		if filterLow != "" {
			if !strings.Contains(strings.ToLower(w.Title), filterLow) &&
				!strings.Contains(strings.ToLower(w.Process), filterLow) {
				continue
			}
		}
		out = append(out, w)
	}
	return out
}

// darwinVirtualKeyCodes maps Harmony key names (special keys, modifiers, and US-ANSI
// alphanumerics/punctuation) to macOS HIToolbox virtual key codes for CGEvent/System Events.
var darwinVirtualKeyCodes = map[string]int{
	"a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9,
	"b": 11, "q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17,
	"1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "=": 24, "equal": 24, "equals": 24, "+": 24, "plus": 24,
	"9": 25, "7": 26, "-": 27, "minus": 27, "dash": 27, "8": 28, "0": 29,
	"]": 30, "rbracket": 30, "o": 31, "u": 32, "[": 33, "lbracket": 33, "i": 34, "p": 35,
	"enter": 36, "return": 36,
	"l": 37, "j": 38, "'": 39, "quote": 39, "k": 40, ";": 41, "semicolon": 41,
	"\\": 42, "backslash": 42, ",": 43, "comma": 43, "/": 44, "slash": 44, "n": 45, "m": 46, ".": 47, "period": 47,
	"tab": 48, "space": 49, "spacebar": 49, " ": 49, "`": 50, "backtick": 50,
	"backspace": 51, "bksp": 51, "bs": 51,
	"esc": 53, "escape": 53,
	"cmd": 55, "command": 55, "win": 55, "lwin": 55, "meta": 55, "super": 55,
	"shift": 56, "lshift": 56, "capslock": 57,
	"alt": 58, "lalt": 58, "option": 58,
	"ctrl": 59, "control": 59, "lctrl": 59,
	"rshift": 60, "ralt": 61, "rctrl": 62, "rwin": 54,
	"delete": 117, "del": 117,
	"home": 115, "end": 119, "pageup": 116, "pgup": 116, "pagedown": 121, "pgdn": 121,
	"left": 123, "right": 124, "down": 125, "up": 126,
	"f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97,
	"f7": 98, "f8": 100, "f9": 101, "f10": 109, "f11": 103, "f12": 111,
}

// mapDarwinKeyCode returns the macOS HIToolbox virtual key code if raw is known.
func mapDarwinKeyCode(raw string) (int, bool) {
	if raw == " " {
		return 49, true
	}
	code, ok := darwinVirtualKeyCodes[strings.ToLower(strings.TrimSpace(raw))]
	return code, ok
}

// mapDarwinModifier maps a Harmony modifier name to its JXA System Events modifier token.
func mapDarwinModifier(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cmd", "command", "win", "lwin", "rwin", "meta", "super":
		return "command down", true
	case "ctrl", "control", "lctrl", "rctrl":
		return "control down", true
	case "alt", "lalt", "ralt", "option":
		return "option down", true
	case "shift", "lshift", "rshift":
		return "shift down", true
	default:
		return "", false
	}
}

// darwinWindowIndexFromHandle extracts the 0-based window index encoded in synthesized
// macOS handles (pid*1000 + idx + 1).
func darwinWindowIndexFromHandle(handle uint64) int {
	if handle == 0 {
		return 0
	}
	rem := handle % 1000
	if rem == 0 {
		return 0
	}
	return int(rem - 1)
}

// splitCommandArgs splits a shell-style argument string while respecting single quotes,
// double quotes, and backslash escapes so arguments like `--file "My Report.pdf"` stay intact.
func splitCommandArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}
		if r == '\\' && !inSingle {
			escaped = true
			hasToken = true
			continue
		}
		if r == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if r == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if (r == ' ' || r == '\t' || r == '\n' || r == '\r') && !inSingle && !inDouble {
			if hasToken {
				out = append(out, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteRune(r)
		hasToken = true
	}
	if escaped {
		cur.WriteByte('\\')
	}
	if hasToken {
		out = append(out, cur.String())
	}
	return out
}

// scaleDarwinSoMForRetina scales logical-point JXA UIElements into Retina pixel space before
// DrawSetOfMark runs on a high-DPI screencapture image, returning the scaled copy and pixel ratios.
func scaleDarwinSoMForRetina(elems []UIElement, originX, originY, logicalW, logicalH, physW, physH int) (scaled []UIElement, physOriginX, physOriginY int, scaleX, scaleY float64) {
	if logicalW <= 0 || logicalH <= 0 || physW <= 0 || physH <= 0 {
		return elems, originX, originY, 1.0, 1.0
	}
	scaleX = float64(physW) / float64(logicalW)
	scaleY = float64(physH) / float64(logicalH)
	if scaleX < 1.2 && scaleY < 1.2 {
		return elems, originX, originY, 1.0, 1.0
	}
	physOriginX = int(math.Round(float64(originX) * scaleX))
	physOriginY = int(math.Round(float64(originY) * scaleY))
	if len(elems) == 0 {
		return nil, physOriginX, physOriginY, scaleX, scaleY
	}
	scaled = make([]UIElement, len(elems))
	for i, el := range elems {
		cp := el
		cp.X = int(math.Round(float64(el.X) * scaleX))
		cp.Y = int(math.Round(float64(el.Y) * scaleY))
		cp.Width = int(math.Round(float64(el.Width) * scaleX))
		cp.Height = int(math.Round(float64(el.Height) * scaleY))
		cp.CenterX = int(math.Round(float64(el.CenterX) * scaleX))
		cp.CenterY = int(math.Round(float64(el.CenterY) * scaleY))
		scaled[i] = cp
	}
	return scaled, physOriginX, physOriginY, scaleX, scaleY
}

// restoreDarwinLogicalResult converts ScreenCaptureResult coordinates from Retina physical pixels
// back to macOS CoreGraphics logical points so coord_space="screenshot" clicks and SoM elements align 1:1.
func restoreDarwinLogicalResult(res *ScreenCaptureResult, logicalOriginX, logicalOriginY, logicalW, logicalH int, origSoM []UIElement) {
	if res == nil || logicalW <= 0 || logicalH <= 0 {
		return
	}
	res.OriginX = logicalOriginX
	res.OriginY = logicalOriginY
	res.SourceWidth = logicalW
	res.SourceHeight = logicalH
	if res.ImageWidth > 0 && res.ImageHeight > 0 {
		res.ScaleX = math.Round(float64(logicalW)/float64(res.ImageWidth)*10000) / 10000
		res.ScaleY = math.Round(float64(logicalH)/float64(res.ImageHeight)*10000) / 10000
	}
	if len(res.SoM) > 0 && len(origSoM) > 0 {
		// Map each drawn SoM element back to its original logical UIElement coordinates.
		// DrawSetOfMark preserves original order of elements that passed visibility checks,
		// so match by Name + ControlType + AutomationID in order.
		cursor := 0
		for i := range res.SoM {
			for j := cursor; j < len(origSoM); j++ {
				if origSoM[j].Name == res.SoM[i].Element.Name &&
					origSoM[j].ControlType == res.SoM[i].Element.ControlType &&
					origSoM[j].AutomationID == res.SoM[i].Element.AutomationID {
					res.SoM[i].Element = origSoM[j]
					cursor = j + 1
					break
				}
			}
		}
	}
}
