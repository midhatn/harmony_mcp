// SPDX-License-Identifier: Apache-2.0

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
