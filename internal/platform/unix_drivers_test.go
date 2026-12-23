// SPDX-License-Identifier: MIT

package platform

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseXrandrDisplays(t *testing.T) {
	sample := `Screen 0: minimum 320 x 200, current 3840 x 1080, maximum 16384 x 16384
HDMI-1 connected 1920x1080+1920+0 (normal left inverted right x axis y axis) 527mm x 296mm
   1920x1080     60.00*+
DP-1 connected primary 1920x1080+0+0 (normal left inverted right x axis y axis) 527mm x 296mm
DP-2 disconnected (normal left inverted right x axis y axis)
`
	got := parseXrandrDisplays(sample)
	if len(got) != 2 {
		t.Fatalf("expected 2 connected displays, got %d: %+v", len(got), got)
	}
	if !got[0].Primary || got[0].Name != "DP-1" || got[0].Index != 0 || got[0].Width != 1920 || got[0].Height != 1080 {
		t.Fatalf("expected primary DP-1 at index 0, got %+v", got[0])
	}
	if got[1].Name != "HDMI-1" || got[1].Index != 1 || got[1].X != 1920 {
		t.Fatalf("unexpected secondary display: %+v", got[1])
	}
}

func TestParseWmctrlWindowsWithExcludeProcesses(t *testing.T) {
	sample := `0x04000001  0 1001 10   20   1200 800  hostbox Harmony IDE - main.go
0x04000002  0 2002 50   60   600  500  hostbox 1Password Vault
0x04000003  0 3003 100  120  900  700  hostbox KeePassXC - passwords.kdbx
`
	procs := map[uint32]string{
		1001: "code",
		2002: "1Password",
		3003: "keepassxc",
	}
	wins := parseWmctrlWindows(sample, 0x04000001, func(pid uint32) string { return procs[pid] }, "", []string{"1password", "KeePassXC.exe"})
	if len(wins) != 1 {
		t.Fatalf("expected 1 non-excluded window, got %d: %+v", len(wins), wins)
	}
	if wins[0].Handle != 0x04000001 || !wins[0].Active || wins[0].Title != "Harmony IDE - main.go" || wins[0].Process != "code" {
		t.Fatalf("unexpected window: %+v", wins[0])
	}
}

func TestLinuxMouseKeyAndScreenshotArgBuilders(t *testing.T) {
	args, err := buildLinuxXdotoolMouseArgs(MouseActionRequest{Action: "click", X: 120, Y: 340})
	if err != nil {
		t.Fatalf("xdotool click: %v", err)
	}
	want := []string{"mousemove", "--sync", "--", "120", "340", "click", "1"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("xdotool click args = %v, want %v", args, want)
	}

	ycmds, err := buildLinuxYdotoolMouseArgs(MouseActionRequest{Action: "right_click", X: 50, Y: 75})
	if err != nil || len(ycmds) != 2 {
		t.Fatalf("ydotool right_click: cmds=%v err=%v", ycmds, err)
	}

	grimArgs := buildLinuxGrimArgs(ScreenCaptureOptions{RegionX: 10, RegionY: 20, RegionW: 300, RegionH: 200})
	wantGrim := []string{"-g", "10,20 300x200", "-t", "png", "-"}
	if !reflect.DeepEqual(grimArgs, wantGrim) {
		t.Fatalf("grim args = %v, want %v", grimArgs, wantGrim)
	}

	impArgs := buildLinuxImportArgs(ScreenCaptureOptions{WindowHandle: 0x1a2b})
	wantImp := []string{"-window", "0x1a2b", "png:-"}
	if !reflect.DeepEqual(impArgs, wantImp) {
		t.Fatalf("import args = %v, want %v", impArgs, wantImp)
	}

	// Shell injection payloads must be rejected by key mappers.
	if _, err := mapLinuxX11Key("enter; rm -rf /"); err == nil {
		t.Fatalf("expected mapLinuxX11Key to reject shell injection payload")
	}
	if _, err := mapLinuxYdotoolKey("$(whoami)"); err == nil {
		t.Fatalf("expected mapLinuxYdotoolKey to reject shell injection payload")
	}
	if ks, err := mapLinuxX11Key("ctrl"); err != nil || ks != "Control_L" {
		t.Fatalf("mapLinuxX11Key(ctrl) = %q, %v", ks, err)
	}
	if code, err := mapLinuxYdotoolKey("enter"); err != nil || code != 28 {
		t.Fatalf("mapLinuxYdotoolKey(enter) = %d, %v", code, err)
	}
}

func TestDarwinParsersAndExcludeProcesses(t *testing.T) {
	scArgs := buildDarwinScreencaptureArgs(ScreenCaptureOptions{RegionX: 5, RegionY: 15, RegionW: 400, RegionH: 300}, "/tmp/out.png")
	wantSC := []string{"-x", "-t", "png", "-R", "5,15,400,300", "/tmp/out.png"}
	if !reflect.DeepEqual(scArgs, wantSC) {
		t.Fatalf("screencapture args = %v, want %v", scArgs, wantSC)
	}

	winJSON := `[
		{"handle":1001001,"title":"Safari - Docs","process":"Safari.app","pid":1001,"x":0,"y":25,"width":1440,"height":900,"active":true},
		{"handle":2002001,"title":"1Password Vault","process":"1Password.app","pid":2002,"x":100,"y":100,"width":800,"height":600,"active":false}
	]`
	wins, err := parseDarwinWindowsJSON([]byte(winJSON), "", []string{"1password"})
	if err != nil {
		t.Fatalf("parseDarwinWindowsJSON: %v", err)
	}
	if len(wins) != 1 || wins[0].Title != "Safari - Docs" {
		t.Fatalf("expected only Safari window after ExcludeProcesses, got %+v", wins)
	}

	dispJSON := `[{"index":0,"name":"Built-in","primary":true,"x":0,"y":0,"width":1512,"height":982,"scale_factor":2}]`
	disps, err := parseDarwinDisplaysJSON([]byte(dispJSON))
	if err != nil || len(disps) != 1 || disps[0].ScaleFactor != 2 {
		t.Fatalf("parseDarwinDisplaysJSON: disps=%+v err=%v", disps, err)
	}

	uiJSON := `[{"name":"Run Tests","control_type":"Button","x":10,"y":20,"width":100,"height":30,"enabled":true}]`
	elems, err := parseDarwinUIElementsJSON([]byte(uiJSON), "run", 10)
	if err != nil || len(elems) != 1 || elems[0].CenterX != 60 || elems[0].CenterY != 35 {
		t.Fatalf("parseDarwinUIElementsJSON: elems=%+v err=%v", elems, err)
	}

	if code, ok := mapDarwinKeyCode("enter"); !ok || code != 36 {
		t.Fatalf("mapDarwinKeyCode(enter) = (%d, %v)", code, ok)
	}
	if mod, ok := mapDarwinModifier("cmd"); !ok || !strings.Contains(mod, "command") {
		t.Fatalf("mapDarwinModifier(cmd) = (%q, %v)", mod, ok)
	}
}

func TestSpacebarEvdevMediaKeysQuotedArgsAndDarwinHelpers(t *testing.T) {
	// 1. Spacebar " " must be reachable across Linux X11, Linux Wayland (ydotool), and macOS!
	if ks, err := mapLinuxX11Key(" "); err != nil || ks != "space" {
		t.Fatalf("mapLinuxX11Key(' ') = (%q, %v), want ('space', nil)", ks, err)
	}
	if code, err := mapLinuxYdotoolKey(" "); err != nil || code != 57 {
		t.Fatalf("mapLinuxYdotoolKey(' ') = (%d, %v), want (57, nil)", code, err)
	}
	if code, ok := mapDarwinKeyCode(" "); !ok || code != 49 {
		t.Fatalf("mapDarwinKeyCode(' ') = (%d, %v), want (49, true)", code, ok)
	}

	// 2. Linux evdev media/volume/printscreen/+ keys must all map cleanly.
	for _, k := range []string{"volume_up", "volume_down", "volume_mute", "media_play_pause", "media_next", "media_prev", "media_stop", "printscreen", "+", "plus"} {
		if code, err := mapLinuxYdotoolKey(k); err != nil || code <= 0 {
			t.Errorf("mapLinuxYdotoolKey(%q) = (%d, %v), expected valid evdev code", k, code, err)
		}
	}

	// 3. macOS key_down/key_up keycode lookup supports modifiers and alphanumerics.
	for _, k := range []string{"shift", "cmd", "ctrl", "alt", "a", "z", "0", "9"} {
		if _, ok := mapDarwinKeyCode(k); !ok {
			t.Errorf("mapDarwinKeyCode(%q) returned ok=false", k)
		}
	}

	// 4. Quoted argument splitting preserves spaces inside quotes.
	gotArgs := splitCommandArgs(`--file "My Report.pdf" --title 'Hello World' plain`)
	wantArgs := []string{"--file", "My Report.pdf", "--title", "Hello World", "plain"}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("splitCommandArgs = %#v, want %#v", gotArgs, wantArgs)
	}

	// 5. macOS synthesized window handle index extraction.
	if idx := darwinWindowIndexFromHandle(1001*1000 + 2 + 1); idx != 2 {
		t.Fatalf("darwinWindowIndexFromHandle = %d, want 2", idx)
	}

	// 6. macOS Retina 2x SoM scaling + logical coordinate restoration on secondary display.
	origElems := []UIElement{
		{Name: "Save", ControlType: "Button", X: 1600, Y: 100, Width: 80, Height: 30, CenterX: 1640, CenterY: 115, Enabled: true},
	}
	scaled, pOX, pOY, sx, sy := scaleDarwinSoMForRetina(origElems, 1512, 0, 1512, 982, 3024, 1964)
	if sx != 2.0 || sy != 2.0 || pOX != 3024 || pOY != 0 || scaled[0].X != 3200 || scaled[0].Width != 160 {
		t.Fatalf("unexpected Retina SoM scaling: pOX=%d pOY=%d sx=%v sy=%v scaled=%+v", pOX, pOY, sx, sy, scaled)
	}
	res := &ScreenCaptureResult{
		ImageWidth:   756,
		ImageHeight:  491,
		OriginX:      pOX,
		OriginY:      pOY,
		SourceWidth:  3024,
		SourceHeight: 1964,
		SoM:          []SoMElement{{ID: 1, Element: scaled[0]}},
	}
	restoreDarwinLogicalResult(res, 1512, 0, 1512, 982, origElems)
	if res.OriginX != 1512 || res.SourceWidth != 1512 || res.ScaleX != 2.0 || res.SoM[0].Element.CenterX != 1640 {
		t.Fatalf("unexpected restored logical result: %+v", res)
	}
}
