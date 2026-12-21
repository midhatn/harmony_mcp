//go:build windows

package platform

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestSanitizeJSONControlChars(t *testing.T) {
	// LinkedIn accessibility labels can include raw ASCII bell (\x07 / \a) bytes.
	raw := "[{\"name\":\"Awab Ali\x07 commented\",\"control_type\":\"Button\",\"automation_id\":\"btn\x01ok\",\"center_x\":100,\"center_y\":200}]"
	clean := sanitizeJSONControlChars(raw)

	var elems []UIElement
	if err := json.Unmarshal([]byte(clean), &elems); err != nil {
		t.Fatalf("expected sanitized UIA JSON to unmarshal cleanly, got: %v", err)
	}
	if len(elems) != 1 || elems[0].CenterX != 100 || elems[0].CenterY != 200 {
		t.Fatalf("unexpected parsed elements: %+v", elems)
	}
}

func TestParseVirtualKeyAliases(t *testing.T) {
	cases := map[string]uint16{
		"add":      0xBB,
		"plus":     0xBB,
		"+":        0xBB,
		"=":        0xBB,
		"subtract": 0xBD,
		"minus":    0xBD,
		"-":        0xBD,
		"multiply": 0x6A,
		"divide":   0x6F,
		"numpad0":  0x60,
		"numpad9":  0x69,
		"spacebar": 0x20,
		"bs":       0x08,
		"apps":     0x5D,
	}
	for k, want := range cases {
		vk, _, err := parseVirtualKey(k)
		if err != nil {
			t.Errorf("parseVirtualKey(%q) unexpected error: %v", k, err)
			continue
		}
		if vk != want {
			t.Errorf("parseVirtualKey(%q) = 0x%X, want 0x%X", k, vk, want)
		}
	}
}

func TestExcludeProcessesMatching(t *testing.T) {
	cases := []struct {
		name     string
		procName string
		exclude  []string
		want     bool
	}{
		{
			name:     "exact lowercase exe match",
			procName: "notepad.exe",
			exclude:  []string{"notepad.exe"},
			want:     true,
		},
		{
			name:     "case-insensitive exe match",
			procName: "NOTEPAD.EXE",
			exclude:  []string{"notepad.exe"},
			want:     true,
		},
		{
			name:     "exclude omits exe suffix",
			procName: "Code.exe",
			exclude:  []string{"CODE"},
			want:     true,
		},
		{
			name:     "process omits exe suffix",
			procName: "1Password",
			exclude:  []string{"1password.exe"},
			want:     true,
		},
		{
			name:     "trims whitespace",
			procName: "  KeePassXC.exe  ",
			exclude:  []string{"  keepassxc  "},
			want:     true,
		},
		{
			name:     "full path matches base process name",
			procName: `C:\Program Files\Google\Chrome\Application\chrome.exe`,
			exclude:  []string{"Chrome"},
			want:     true,
		},
		{
			name:     "matches one of multiple exclusions",
			procName: "firefox.exe",
			exclude:  []string{"chrome.exe", "Firefox", "msedge.exe"},
			want:     true,
		},
		{
			name:     "ignores blank and bare exe entries alongside valid entry",
			procName: "notepad.exe",
			exclude:  []string{"", "   ", ".exe", "NOTEPAD"},
			want:     true,
		},
		{
			name:     "nil exclude list never matches",
			procName: "notepad.exe",
			exclude:  nil,
			want:     false,
		},
		{
			name:     "empty exclude list never matches",
			procName: "notepad.exe",
			exclude:  []string{},
			want:     false,
		},
		{
			name:     "only blank or dot-exe entries never match",
			procName: "notepad.exe",
			exclude:  []string{"", "   ", ".exe"},
			want:     false,
		},
		{
			name:     "empty process name never matches",
			procName: "",
			exclude:  []string{"notepad.exe"},
			want:     false,
		},
		{
			name:     "unrelated process does not match",
			procName: "explorer.exe",
			exclude:  []string{"chrome.exe", "firefox.exe"},
			want:     false,
		},
		{
			name:     "prefix substring does not false-match chromedriver",
			procName: "chromedriver.exe",
			exclude:  []string{"chrome"},
			want:     false,
		},
		{
			name:     "prefix substring does not false-match notepad++",
			procName: "notepad++.exe",
			exclude:  []string{"notepad.exe"},
			want:     false,
		},
		{
			name:     "suffix substring does not false-match vscode",
			procName: "vscode.exe",
			exclude:  []string{"code"},
			want:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isProcessExcluded(tc.procName, tc.exclude)
			if got != tc.want {
				t.Fatalf("isProcessExcluded(%q, %v) = %v, want %v", tc.procName, tc.exclude, got, tc.want)
			}
		})
	}
}

func TestFormatUIAQueryLine(t *testing.T) {
	got := formatUIAQueryLine(1234, 150, true, 0, nil, nil, "Save")
	want := "1234|150|1|2500|||Save\n"
	if got != want {
		t.Fatalf("formatUIAQueryLine(empty excludes) = %q, want %q", got, want)
	}

	got = formatUIAQueryLine(
		999,
		80,
		false,
		1000,
		[]uint32{0, 42, 77},
		[]string{"1Password.exe", "bad|name\n,x"},
		"ok|now\nplease",
	)
	want = "999|80|0|1000|42,77|1password,badnamex|ok now please\n"
	if got != want {
		t.Fatalf("formatUIAQueryLine(with excludes) = %q, want %q", got, want)
	}
}

func TestInspectUIExcludeProcesses(t *testing.T) {
	backend := &windowsBackend{}
	sampleElems := []UIElement{
		{Name: "Run", ControlType: "Button", CenterX: 100, CenterY: 200, Enabled: true},
	}

	t.Run("matching window process skips inspection", func(t *testing.T) {
		queryCalled := false
		snapshotCalled := false
		titleCalled := false

		elems, title, err := backend.inspectUIWith(
			context.Background(),
			UIInspectOptions{
				WindowHandle:     0x100,
				ExcludeProcesses: []string{"1PASSWORD", "keepassxc.exe"},
			},
			func() uintptr { return 0 },
			func(uintptr) string {
				titleCalled = true
				return "1Password Vault"
			},
			func(uintptr) uint32 { return 555 },
			func(pid uint32) string {
				if pid == 555 {
					return "1Password.exe"
				}
				return ""
			},
			func(map[string]struct{}) (map[uint32]struct{}, []uint32) {
				snapshotCalled = true
				return nil, nil
			},
			func(context.Context, uint64, int, bool, int, string, []uint32, []string) ([]UIElement, error) {
				queryCalled = true
				return sampleElems, nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(elems) != 0 || title != "" {
			t.Fatalf("expected empty elements and empty title for excluded window, got elems=%+v title=%q", elems, title)
		}
		if queryCalled || snapshotCalled || titleCalled {
			t.Fatalf("expected excluded window to short-circuit (query=%v snapshot=%v title=%v)", queryCalled, snapshotCalled, titleCalled)
		}
	})

	t.Run("matching window via snapshot fallback skips elevated process", func(t *testing.T) {
		queryCalled := false

		elems, title, err := backend.inspectUIWith(
			context.Background(),
			UIInspectOptions{
				ExcludeProcesses: []string{"Taskmgr.exe"},
			},
			func() uintptr { return 0x200 },
			func(uintptr) string { return "Task Manager" },
			func(uintptr) uint32 { return 888 },
			func(uint32) string { return "" }, // simulates OpenProcess access denied
			func(set map[string]struct{}) (map[uint32]struct{}, []uint32) {
				if _, ok := set["taskmgr"]; !ok {
					t.Fatalf("expected normalized 'taskmgr' in exclude set, got %+v", set)
				}
				return map[uint32]struct{}{888: {}}, []uint32{888}
			},
			func(context.Context, uint64, int, bool, int, string, []uint32, []string) ([]UIElement, error) {
				queryCalled = true
				return sampleElems, nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(elems) != 0 || title != "" {
			t.Fatalf("expected empty result for excluded elevated window, got elems=%+v title=%q", elems, title)
		}
		if queryCalled {
			t.Fatalf("expected UIA worker not to be called for excluded elevated window")
		}
	})

	t.Run("non-matching window inspects and forwards excluded PIDs and names", func(t *testing.T) {
		var gotPIDs []uint32
		var gotNames []string

		elems, title, err := backend.inspectUIWith(
			context.Background(),
			UIInspectOptions{
				WindowHandle:     0x300,
				MaxElements:      50,
				InteractiveOnly:  true,
				Query:            "Run",
				ExcludeProcesses: []string{"KeePassXC.exe", "1Password"},
			},
			func() uintptr { return 0 },
			func(uintptr) string { return "Harmony IDE" },
			func(uintptr) uint32 { return 101 },
			func(uint32) string { return "Code.exe" },
			func(map[string]struct{}) (map[uint32]struct{}, []uint32) {
				return map[uint32]struct{}{202: {}, 303: {}}, []uint32{202, 303}
			},
			func(_ context.Context, hwnd uint64, maxElems int, interOnly bool, _ int, q string, excludedPIDs []uint32, excludedNames []string) ([]UIElement, error) {
				if hwnd != 0x300 || maxElems != 50 || !interOnly || q != "Run" {
					t.Fatalf("unexpected UIA query args: hwnd=%d max=%d inter=%v q=%q", hwnd, maxElems, interOnly, q)
				}
				gotPIDs = excludedPIDs
				gotNames = excludedNames
				return sampleElems, nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if title != "Harmony IDE" || len(elems) != 1 || elems[0].Name != "Run" {
			t.Fatalf("unexpected non-excluded inspection result: title=%q elems=%+v", title, elems)
		}
		if !reflect.DeepEqual(gotPIDs, []uint32{202, 303}) {
			t.Fatalf("excludedPIDs = %v, want [202 303]", gotPIDs)
		}
		if !reflect.DeepEqual(gotNames, []string{"1password", "keepassxc"}) {
			t.Fatalf("excludedNames = %v, want [1password keepassxc]", gotNames)
		}
	})

	t.Run("empty exclude list skips process lookups", func(t *testing.T) {
		pidCalled := false
		snapshotCalled := false

		elems, title, err := backend.inspectUIWith(
			context.Background(),
			UIInspectOptions{WindowHandle: 0x400},
			func() uintptr { return 0 },
			func(uintptr) string { return "Notepad" },
			func(uintptr) uint32 {
				pidCalled = true
				return 111
			},
			func(uint32) string { return "notepad.exe" },
			func(map[string]struct{}) (map[uint32]struct{}, []uint32) {
				snapshotCalled = true
				return nil, nil
			},
			func(_ context.Context, _ uint64, _ int, _ bool, _ int, _ string, excludedPIDs []uint32, excludedNames []string) ([]UIElement, error) {
				if len(excludedPIDs) != 0 || len(excludedNames) != 0 {
					t.Fatalf("expected empty excludes, got pids=%v names=%v", excludedPIDs, excludedNames)
				}
				return sampleElems, nil
			},
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pidCalled || snapshotCalled {
			t.Fatalf("expected no process lookups when ExcludeProcesses is empty (pid=%v snapshot=%v)", pidCalled, snapshotCalled)
		}
		if title != "Notepad" || len(elems) != 1 {
			t.Fatalf("unexpected result: title=%q elems=%+v", title, elems)
		}
	})
}
