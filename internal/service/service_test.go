// SPDX-License-Identifier: MIT

package service

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

type recordedCall struct {
	name string
	args []string
}

type fakeRunner struct {
	mu      sync.Mutex
	calls   []recordedCall
	handler func(name string, args []string) (string, string, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{name: name, args: append([]string(nil), args...)})
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(name, args)
	}
	return "", "", nil
}

func (f *fakeRunner) snapshot() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func assertValidXML(t *testing.T, doc string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("invalid XML document: %v\n%s", err, doc)
		}
	}
}

func TestRenderSystemdUnitAndInjectionEscaping(t *testing.T) {
	spec := Spec{
		BinaryPath: `/opt/harmony mcp/bin/harmony-mcp`,
		StartArgs:  []string{"start", "--lan", "--config", `/srv/cfg/%u/$HOME/"quoted"\path.yaml`},
		WorkingDir: `/srv/work/100%clean`,
		PathEnv:    `/home/tester/.nvm/versions/node/v22/bin:/usr/local/go/bin:/usr/bin:/bin:/opt/a"b%n\c`,
	}

	unit, err := RenderSystemdUnit(spec)
	if err != nil {
		t.Fatalf("RenderSystemdUnit: %v", err)
	}
	for _, want := range []string{
		"[Unit]",
		"[Service]",
		"Type=simple",
		"Restart=on-failure",
		"RestartSec=3",
		"[Install]",
		"WantedBy=default.target",
		`ExecStart="/opt/harmony mcp/bin/harmony-mcp" "start" "--lan" "--config" "/srv/cfg/%%u/$$HOME/\"quoted\"\\path.yaml"`,
		`WorkingDirectory=/srv/work/100%%clean`,
		`Environment="PATH=/home/tester/.nvm/versions/node/v22/bin:/usr/local/go/bin:/usr/bin:/bin:/opt/a\"b%%n\\c"`,
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("systemd unit missing %q:\n%s", want, unit)
		}
	}

	// Directive injection via newlines, trailing-backslash line continuation, or NUL bytes must be rejected across every field.
	badSpecs := []Spec{
		{BinaryPath: "/usr/bin/harmony-mcp\nExecStartPre=/bin/evil"},
		{BinaryPath: "/usr/bin/harmony-mcp", StartArgs: []string{"start", "--handle", "pc\r\nUser=root"}},
		{BinaryPath: "/usr/bin/harmony-mcp", WorkingDir: "/tmp/dir\nExecStop=/bin/evil"},
		{BinaryPath: "/usr/bin/harmony-mcp", WorkingDir: `/tmp/dir\`},
		{BinaryPath: "/usr/bin/harmony-mcp", PathEnv: "/usr/bin\nEnvironment=LD_PRELOAD=/tmp/pwn.so"},
		{BinaryPath: "relative/harmony-mcp"},
		{BinaryPath: "/usr/bin/harmony-mcp", ServiceName: "../escape"},
		{BinaryPath: "/usr/bin/harmony-mcp", ServiceName: "a/b"},
		{BinaryPath: "/usr/bin/harmony-mcp\x00evil"},
	}
	for i, bad := range badSpecs {
		if _, err := RenderSystemdUnit(bad); err == nil {
			t.Fatalf("expected bad spec #%d to be rejected, but succeeded: %+v", i, bad)
		}
	}
}

func TestRenderLaunchdPlistAndXMLEscaping(t *testing.T) {
	spec := Spec{
		BinaryPath:  `/Applications/Harmony & MCP/harmony-mcp`,
		StartArgs:   []string{"start", "--tunnel", "tailscale-serve", "--config", `/tmp/a</string><key>Evil</key><string>b.yaml`},
		WorkingDir:  `/tmp/work & dir`,
		PathEnv:     `/opt/homebrew/bin:/usr/local/go/bin:/usr/bin:/bin`,
		LogDir:      `/tmp/logs`,
		LaunchLabel: DefaultLaunchLabel,
	}

	plist, err := RenderLaunchdPlist(spec)
	if err != nil {
		t.Fatalf("RenderLaunchdPlist: %v", err)
	}
	assertValidXML(t, plist)

	for _, want := range []string{
		"<key>Label</key>",
		"<string>com.harmony.mcp</string>",
		"<key>RunAtLoad</key>",
		"<true/>",
		"<key>KeepAlive</key>",
		"<key>SuccessfulExit</key>",
		"<false/>",
		"<key>ThrottleInterval</key>",
		"<integer>3</integer>",
		"<key>EnvironmentVariables</key>",
		"<key>PATH</key>",
		"<string>/opt/homebrew/bin:/usr/local/go/bin:/usr/bin:/bin</string>",
		"<string>/Applications/Harmony &amp; MCP/harmony-mcp</string>",
		"&lt;/string&gt;&lt;key&gt;Evil&lt;/key&gt;&lt;string&gt;",
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("launchd plist missing %q:\n%s", want, plist)
		}
	}
	if strings.Contains(plist, "<key>Evil</key>") {
		t.Fatalf("XML injection succeeded in launchd plist:\n%s", plist)
	}

	if _, err := RenderLaunchdPlist(Spec{BinaryPath: "/usr/local/bin/harmony-mcp", LaunchLabel: "../evil"}); err == nil {
		t.Fatalf("expected path traversal launchd label to be rejected")
	}
}

func TestRenderWindowsTaskXMLAndStartupScriptEscaping(t *testing.T) {
	spec := Spec{
		BinaryPath: `C:\Program Files\Harmony & MCP\harmony-mcp.exe`,
		StartArgs:  []string{"start", "--lan", "--config", `C:\Users\demo\My Config & %TEMP%\config.yaml`},
		WorkingDir: `C:\Users\demo\Work & Dir`,
		PathEnv:    `C:\Tools\Go\bin;C:\Tools\Node;%USERPROFILE%\bin`,
		UserID:     `CORP\demo&<user>`,
		TaskName:   DefaultTaskName,
	}

	taskXML, err := RenderWindowsTaskXML(spec)
	if err != nil {
		t.Fatalf("RenderWindowsTaskXML: %v", err)
	}
	assertValidXML(t, taskXML)
	for _, want := range []string{
		"<LogonType>InteractiveToken</LogonType>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		"<LogonTrigger>",
		`<UserId>CORP\demo&amp;&lt;user&gt;</UserId>`,
		"<RestartOnFailure>",
		"<Command>C:\\Program Files\\Harmony &amp; MCP\\harmony-mcp.exe</Command>",
		`--config &#34;C:\Users\demo\My Config &amp; %TEMP%\config.yaml&#34;`,
	} {
		if !strings.Contains(taskXML, want) {
			t.Fatalf("Windows task XML missing %q:\n%s", want, taskXML)
		}
	}
	var parsedTask struct {
		Triggers struct {
			LogonTrigger struct {
				UserID string `xml:"UserId"`
			} `xml:"LogonTrigger"`
		} `xml:"Triggers"`
		Principals struct {
			Principal struct {
				UserID   string `xml:"UserId"`
				RunLevel string `xml:"RunLevel"`
			} `xml:"Principal"`
		} `xml:"Principals"`
		Actions struct {
			Exec struct {
				Command          string `xml:"Command"`
				Arguments        string `xml:"Arguments"`
				WorkingDirectory string `xml:"WorkingDirectory"`
			} `xml:"Exec"`
		} `xml:"Actions"`
	}
	if err := xml.Unmarshal([]byte(taskXML), &parsedTask); err != nil {
		t.Fatalf("xml.Unmarshal Windows task XML: %v", err)
	}
	if parsedTask.Triggers.LogonTrigger.UserID != spec.UserID {
		t.Fatalf("decoded LogonTrigger <UserId> = %q, want %q", parsedTask.Triggers.LogonTrigger.UserID, spec.UserID)
	}
	if parsedTask.Principals.Principal.UserID != spec.UserID {
		t.Fatalf("decoded Principal <UserId> = %q, want %q", parsedTask.Principals.Principal.UserID, spec.UserID)
	}
	if parsedTask.Actions.Exec.Command != spec.BinaryPath {
		t.Fatalf("decoded <Command> = %q, want %q", parsedTask.Actions.Exec.Command, spec.BinaryPath)
	}
	wantArgs := `start --lan --config "C:\Users\demo\My Config & %TEMP%\config.yaml"`
	if parsedTask.Actions.Exec.Arguments != wantArgs {
		t.Fatalf("decoded <Arguments> = %q, want %q", parsedTask.Actions.Exec.Arguments, wantArgs)
	}
	if strings.Contains(taskXML, "HighestAvailable") {
		t.Fatalf("Windows task XML must NEVER request HighestAvailable elevation")
	}

	// Verify CommandLineToArgvW quote + backslash edge cases in Task XML.
	qArg, err := QuoteWindowsCommandLineArg(`C:\dir with spaces\"quoted"\`)
	if err != nil {
		t.Fatalf("QuoteWindowsCommandLineArg: %v", err)
	}
	if qArg != `"C:\dir with spaces\\\"quoted\"\\"` {
		t.Fatalf("unexpected CommandLineToArgvW escaping: got %s", qArg)
	}

	// Verify QuoteWindowsCmdArg doubles trailing backslashes so Win32 CommandLineToArgvW preserves boundaries.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{`C:\Users\demo\cfg\`, `"C:\Users\demo\cfg\\"`},
		{`C:\Users\demo\cfg\\`, `"C:\Users\demo\cfg\\\\"`},
		{`%TEMP%\dir\`, `"%%TEMP%%\dir\\"`},
	} {
		got, err := QuoteWindowsCmdArg(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("QuoteWindowsCmdArg(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}

	// Verify Windows Startup .cmd escaping neutralizes %, !, &, |, >, <, ^ and trailing backslashes while preserving root /D "C:\".
	cmdSpec := Spec{
		BinaryPath: `C:\Apps\Harmony & Co\harmony-mcp.exe`,
		StartArgs:  []string{"start", "--config", `C:\Data\%COMSPEC%&whoami|calc!PATH!\`, "--lan"},
		WorkingDir: `C:\`,
		PathEnv:    `C:\Go\bin;C:\Node\%PATH%`,
	}
	script, err := RenderWindowsStartupScript(cmdSpec)
	if err != nil {
		t.Fatalf("RenderWindowsStartupScript: %v", err)
	}
	for _, want := range []string{
		"@echo off\r\n",
		"setlocal DisableDelayedExpansion\r\n",
		`set "PATH=C:\Go\bin;C:\Node\%%PATH%%"`,
		`start "" /B /D "C:\" "C:\Apps\Harmony & Co\harmony-mcp.exe" "start" "--config" "C:\Data\%%COMSPEC%%&whoami|calc!PATH!\\" "--lan"`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("Windows startup script missing %q:\n%s", want, script)
		}
	}

	// Double quotes in .cmd args or PATH must fail closed to prevent quote breakout injection.
	if _, err := RenderWindowsStartupScript(Spec{
		BinaryPath: `C:\Apps\harmony-mcp.exe`,
		StartArgs:  []string{"start", "--config", `C:\evil"&calc.exe`},
	}); err == nil {
		t.Fatalf("expected double-quote injection payload in Windows .cmd startup script to fail closed")
	}
	if _, err := RenderWindowsStartupScript(Spec{
		BinaryPath: `C:\Apps\harmony-mcp.exe`,
		PathEnv:    `C:\Go\bin"&calc.exe`,
	}); err == nil {
		t.Fatalf("expected double-quote injection payload in Windows .cmd PATH to fail closed")
	}
}

func TestCaptureLoginPATHIgnoresMOTDAndDeduplicates(t *testing.T) {
	runner := &fakeRunner{
		handler: func(name string, args []string) (string, string, error) {
			if name != "/bin/zsh" || len(args) != 2 || args[0] != "-lc" {
				t.Fatalf("unexpected login shell invocation: %s %v", name, args)
			}
			// Simulate noisy shell profile MOTD before and after the marker.
			return "Welcome to Dev Box!\n" +
				loginPathStartMarker + "/home/u/.nvm/bin:/usr/local/go/bin:/usr/bin:/usr/local/go/bin:" + loginPathEndMarker +
				"\nconda activated\n", "", nil
		},
	}

	got := CaptureLoginPATH(context.Background(), "linux", "/bin/zsh", "/usr/bin:/home/u/.local/bin", runner)
	want := "/home/u/.nvm/bin:/usr/local/go/bin:/usr/bin:/home/u/.local/bin:/usr/local/bin:/bin:/usr/sbin:/sbin"
	if got != want {
		t.Fatalf("CaptureLoginPATH:\n got: %q\nwant: %q", got, want)
	}

	// On failure, fallback PATH + OS system paths are still preserved cleanly.
	failRunner := &fakeRunner{
		handler: func(string, []string) (string, string, error) {
			return "", "shell failed", errors.New("exit 1")
		},
	}
	macGot := CaptureLoginPATH(context.Background(), "darwin", "/bin/zsh", "/custom/bin:/opt/homebrew/bin", failRunner)
	if !strings.Contains(macGot, "/custom/bin") || !strings.Contains(macGot, "/opt/homebrew/bin") || !strings.Contains(macGot, "/usr/bin") {
		t.Fatalf("expected fallback + homebrew PATH on darwin, got %q", macGot)
	}

	// Windows sanitizes & deduplicates case-insensitively without invoking any shell.
	winRunner := &fakeRunner{}
	winGot := CaptureLoginPATH(context.Background(), "windows", "", `C:\Go\bin;c:\go\bin;C:\Bad"Quote;C:\Node`, winRunner)
	if winGot != `C:\Go\bin;C:\Node` {
		t.Fatalf("unexpected Windows sanitized PATH: %q", winGot)
	}
	if len(winRunner.snapshot()) != 0 {
		t.Fatalf("Windows PATH capture must not execute a subprocess")
	}
}

func TestManagerLifecycleLinuxSystemdIdempotent(t *testing.T) {
	home := t.TempDir()
	active := false
	enabled := false
	restartCount := 0
	runner := &fakeRunner{
		handler: func(name string, args []string) (string, string, error) {
			if name != "systemctl" || len(args) < 2 || args[0] != "--user" {
				t.Fatalf("unexpected command: %s %v", name, args)
			}
			switch args[1] {
			case "daemon-reload":
				return "", "", nil
			case "enable":
				enabled = true
				return "", "", nil
			case "restart":
				active = true
				restartCount++
				return "", "", nil
			case "disable":
				active, enabled = false, false
				return "", "", nil
			case "is-active":
				if active {
					return "active\n", "", nil
				}
				return "inactive\n", "", errors.New("exit 3")
			case "is-enabled":
				if enabled {
					return "enabled\n", "", nil
				}
				return "disabled\n", "", errors.New("exit 1")
			}
			return "", "", nil
		},
	}

	mgr := NewManager(Env{GOOS: "linux", HomeDir: home, Runner: runner})
	spec := Spec{
		BinaryPath: "/usr/local/bin/harmony-mcp",
		StartArgs:  []string{"start", "--headless", "--tunnel", "tailscale-serve"},
		PathEnv:    "/usr/local/go/bin:/usr/bin:/bin",
	}

	// Dry-run writes nothing and invokes zero commands.
	dryRes, err := mgr.Install(context.Background(), spec, BackendAuto, true)
	if err != nil {
		t.Fatalf("dry-run install: %v", err)
	}
	if !dryRes.DryRun || dryRes.Activated || fileExists(dryRes.UnitPath) || len(runner.snapshot()) != 0 {
		t.Fatalf("dry-run mutated state: res=%+v calls=%v", dryRes, runner.snapshot())
	}

	// Real install writes ~/.config/systemd/user/harmony-mcp.service with 0600 permissions.
	res, err := mgr.Install(context.Background(), spec, BackendAuto, false)
	if err != nil {
		t.Fatalf("install systemd: %v", err)
	}
	wantPath := filepath.Join(home, ".config", "systemd", "user", "harmony-mcp.service")
	if res.Backend != BackendSystemd || res.UnitPath != wantPath || !res.Activated {
		t.Fatalf("unexpected install result: %+v", res)
	}
	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatalf("stat unit file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on systemd unit, got %o", info.Mode().Perm())
	}

	// Re-installing with updated flags must restart the active unit so updated flags take effect immediately.
	updatedSpec := spec
	updatedSpec.StartArgs = []string{"start", "--headless", "--tls"}
	if _, err := mgr.Install(context.Background(), updatedSpec, BackendAuto, false); err != nil {
		t.Fatalf("second idempotent install failed: %v", err)
	}
	if restartCount != 2 {
		t.Fatalf("expected systemctl --user restart on both install and re-install, got restartCount=%d", restartCount)
	}

	st, err := mgr.Status(context.Background(), spec, BackendAuto)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !st.Installed || !st.Running || !st.Enabled {
		t.Fatalf("expected installed+running+enabled, got %+v", st)
	}

	// Uninstall removes unit cleanly; second uninstall is also idempotent.
	u1, err := mgr.Uninstall(context.Background(), spec, BackendAuto)
	if err != nil || u1.Installed || fileExists(wantPath) {
		t.Fatalf("uninstall failed: err=%v st=%+v exists=%v", err, u1, fileExists(wantPath))
	}
	if _, err := mgr.Uninstall(context.Background(), spec, BackendAuto); err != nil {
		t.Fatalf("second idempotent uninstall failed: %v", err)
	}
	stAfter, err := mgr.Status(context.Background(), spec, BackendAuto)
	if err != nil || stAfter.Installed || stAfter.Running {
		t.Fatalf("expected not installed after uninstall, got err=%v st=%+v", err, stAfter)
	}
}

func TestManagerLifecycleDarwinLaunchd(t *testing.T) {
	home := t.TempDir()
	loaded := false
	failBootoutOnUninstall := false
	sawLegacyUnload := false
	runner := &fakeRunner{
		handler: func(name string, args []string) (string, string, error) {
			if name != "launchctl" || len(args) < 2 {
				t.Fatalf("unexpected command: %s %v", name, args)
			}
			switch args[0] {
			case "bootout":
				if failBootoutOnUninstall {
					return "", "bootout unsupported", errors.New("exit 1")
				}
				loaded = false
				return "", "", nil
			case "unload":
				sawLegacyUnload = true
				loaded = false
				return "", "", nil
			case "bootstrap":
				loaded = true
				return "", "", nil
			case "print":
				if loaded {
					return "gui/501/com.harmony.mcp = {\n\tstate = running\n}\n", "", nil
				}
				return "", "Could not find service", errors.New("exit 113")
			}
			return "", "", nil
		},
	}

	mgr := NewManager(Env{GOOS: "darwin", HomeDir: home, UID: 501, Runner: runner})
	spec := Spec{
		BinaryPath: "/usr/local/bin/harmony-mcp",
		StartArgs:  []string{"start", "--lan"},
		PathEnv:    "/opt/homebrew/bin:/usr/bin:/bin",
	}

	res, err := mgr.Install(context.Background(), spec, BackendAuto, false)
	if err != nil {
		t.Fatalf("install launchd: %v", err)
	}
	wantPath := filepath.Join(home, "Library", "LaunchAgents", "com.harmony.mcp.plist")
	if res.Backend != BackendLaunchd || res.UnitPath != wantPath || !res.Activated {
		t.Fatalf("unexpected launchd install result: %+v", res)
	}
	data, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	assertValidXML(t, string(data))

	st, err := mgr.Status(context.Background(), spec, BackendAuto)
	if err != nil || !st.Installed || !st.Running || !st.Enabled {
		t.Fatalf("unexpected launchd status: err=%v st=%+v", err, st)
	}

	// Uninstall must fall back to legacy `launchctl unload -w` if `bootout` fails.
	failBootoutOnUninstall = true
	if _, err := mgr.Uninstall(context.Background(), spec, BackendAuto); err != nil {
		t.Fatalf("uninstall launchd: %v", err)
	}
	if !sawLegacyUnload {
		t.Fatalf("expected uninstallLaunchd to fall back to launchctl unload -w when bootout fails")
	}
	if fileExists(wantPath) {
		t.Fatalf("expected plist removed after uninstall")
	}
}

func TestManagerLifecycleWindowsSchtasksAndUnprivilegedFallback(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, "AppData", "Roaming")
	localAppData := filepath.Join(home, "AppData", "Local")

	// 1. Happy path: user-level schtasks succeeds, populates <UserId> from Env.Username, and cleans any stale Startup fallback.
	taskRegistered := false
	okRunner := &fakeRunner{
		handler: func(name string, args []string) (string, string, error) {
			if name != "schtasks" || len(args) < 1 {
				t.Fatalf("unexpected command: %s %v", name, args)
			}
			switch args[0] {
			case "/Create":
				taskRegistered = true
				return "SUCCESS", "", nil
			case "/Query":
				if !taskRegistered {
					return "", "ERROR: The system cannot find the file specified.", errors.New("exit 1")
				}
				return "TaskName: \\HarmonyMCP\r\nStatus: Ready\r\n", "", nil
			case "/Delete":
				taskRegistered = false
				return "SUCCESS", "", nil
			}
			return "", "", nil
		},
	}

	env := Env{GOOS: "windows", HomeDir: home, AppData: appData, LocalAppData: localAppData, Username: `HOST\demo-user`, Runner: okRunner}
	mgr := NewManager(env)
	spec := Spec{
		BinaryPath: `C:\Tools\harmony-mcp.exe`,
		StartArgs:  []string{"start", "--lan", "--tray"},
	}

	// Seed a stale Startup fallback script first; succeeding schtasks auto install must remove it.
	staleStartup, err := WindowsStartupScriptPath(env, DefaultServiceName)
	if err != nil {
		t.Fatalf("WindowsStartupScriptPath: %v", err)
	}
	if err := writeFilePrivate(staleStartup, []byte("@echo off\r\n")); err != nil {
		t.Fatalf("seed stale startup script: %v", err)
	}

	res, err := mgr.Install(context.Background(), spec, BackendAuto, false)
	if err != nil || res.Backend != BackendWindowsTask || !res.Activated {
		t.Fatalf("windows schtasks install failed: err=%v res=%+v", err, res)
	}
	if fileExists(staleStartup) {
		t.Fatalf("expected stale fallback Startup script %s removed once schtasks install succeeded", staleStartup)
	}
	xmlBytes, err := os.ReadFile(res.UnitPath)
	if err != nil {
		t.Fatalf("read written task XML: %v", err)
	}
	if strings.Count(string(xmlBytes), `<UserId>HOST\demo-user</UserId>`) != 2 {
		t.Fatalf("expected <UserId> in both LogonTrigger and Principal:\n%s", string(xmlBytes))
	}
	st, err := mgr.Status(context.Background(), spec, BackendAuto)
	if err != nil || !st.Installed || !st.Enabled || st.Running {
		t.Fatalf("windows schtasks status mismatch: err=%v st=%+v", err, st)
	}
	if _, err := mgr.Uninstall(context.Background(), spec, BackendAuto); err != nil {
		t.Fatalf("windows schtasks uninstall failed: %v", err)
	}
	if fileExists(res.UnitPath) {
		t.Fatalf("expected task XML removed on uninstall")
	}

	// 2. Fallback path: non-admin account where schtasks /Create returns Access Denied -> auto falls back to %APPDATA% Startup script!
	denyRunner := &fakeRunner{
		handler: func(name string, args []string) (string, string, error) {
			return "", "ERROR: Access is denied.", errors.New("exit 1")
		},
	}
	fbMgr := NewManager(Env{GOOS: "windows", HomeDir: home, AppData: appData, LocalAppData: localAppData, Runner: denyRunner})
	fbRes, err := fbMgr.Install(context.Background(), spec, BackendAuto, false)
	if err != nil {
		t.Fatalf("windows auto fallback install failed: %v", err)
	}
	if fbRes.Backend != BackendWindowsStartup || !fbRes.Activated || len(fbRes.Warnings) == 0 {
		t.Fatalf("expected startup fallback result with warning, got %+v", fbRes)
	}
	if !fileExists(fbRes.UnitPath) {
		t.Fatalf("expected startup script written at %s", fbRes.UnitPath)
	}

	// Auto status discovers the Startup fallback cleanly.
	fbSt, err := fbMgr.Status(context.Background(), spec, BackendAuto)
	if err != nil || !fbSt.Installed || fbSt.Backend != BackendWindowsStartup {
		t.Fatalf("expected auto status to find Startup script, got err=%v st=%+v", err, fbSt)
	}

	// Auto uninstall removes the Startup script cleanly.
	if _, err := fbMgr.Uninstall(context.Background(), spec, BackendAuto); err != nil {
		t.Fatalf("windows auto fallback uninstall failed: %v", err)
	}
	if fileExists(fbRes.UnitPath) {
		t.Fatalf("expected fallback startup script removed on auto uninstall")
	}
}

func TestBuildStartArgsValidation(t *testing.T) {
	args, err := BuildStartArgs(StartOptions{
		ConfigPath: "/etc/harmony/config.yaml",
		LAN:        true,
		Tunnel:     "tailscale-serve",
		Handle:     "@server-1",
		Host:       "0.0.0.0",
		Port:       8765,
		Profile:    "balanced",
		Headless:   true,
		Stateful:   true,
	})
	if err != nil {
		t.Fatalf("BuildStartArgs valid: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"start", "--config /etc/harmony/config.yaml", "--lan", "--tunnel tailscale-serve", "--handle server-1", "--port 8765", "--profile balanced", "--headless", "--stateful"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in %q", want, joined)
		}
	}

	invalidCases := []StartOptions{
		{Port: 70000},
		{Port: -1},
		{Tunnel: "ssh-evil"},
		{Profile: "root"},
		{Handle: "bad handle!"},
		{Host: "127.0.0.1 --evil"},
		{ConfigPath: "/tmp/a\nb.yaml"},
	}
	for i, tc := range invalidCases {
		if _, err := BuildStartArgs(tc); err == nil {
			t.Fatalf("expected invalid StartOptions #%d to fail: %+v", i, tc)
		}
	}
}
