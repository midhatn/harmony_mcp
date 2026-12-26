// SPDX-License-Identifier: MIT

package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"strings"
)

// QuoteSystemdArg safely quotes a single ExecStart token for systemd unit files.
// It rejects control characters and escapes backslashes, double quotes, specifiers (%),
// and environment expansions ($) so adversarial paths/flags cannot inject directives or expansions.
func QuoteSystemdArg(arg string) (string, error) {
	if err := rejectControlChars("systemd arg", arg); err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(len(arg) + 8)
	b.WriteByte('"')
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '%':
			b.WriteString("%%")
		case '$':
			b.WriteString("$$")
		default:
			b.WriteByte(arg[i])
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}

// QuoteSystemdEnv safely formats a systemd Environment="KEY=VALUE" assignment.
func QuoteSystemdEnv(key, val string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("systemd env key cannot be empty")
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return "", fmt.Errorf("invalid systemd env key %q", key)
		}
	}
	if err := rejectControlChars("systemd env value", val); err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(len(key) + len(val) + 8)
	b.WriteByte('"')
	b.WriteString(key)
	b.WriteByte('=')
	for i := 0; i < len(val); i++ {
		switch val[i] {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '%':
			b.WriteString("%%")
		default:
			b.WriteByte(val[i])
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}

// escapeSystemdPath validates a single-path directive (e.g. WorkingDirectory=),
// escaping % specifiers and failing closed on trailing backslashes that would trigger
// systemd.syntax(7) line continuation into the following directive.
func escapeSystemdPath(p string) (string, error) {
	if err := rejectControlChars("systemd path", p); err != nil {
		return "", err
	}
	if strings.HasSuffix(p, `\`) {
		return "", fmt.Errorf("systemd WorkingDirectory %q must not end with a trailing backslash", p)
	}
	return strings.ReplaceAll(p, "%", "%%"), nil
}

// RenderSystemdUnit generates a clean Linux systemd --user service unit file.
func RenderSystemdUnit(spec Spec) (string, error) {
	if err := ValidateSpec(spec); err != nil {
		return "", err
	}
	s := spec.withDefaults()

	tokens := make([]string, 0, 1+len(s.StartArgs))
	qBin, err := QuoteSystemdArg(s.BinaryPath)
	if err != nil {
		return "", err
	}
	tokens = append(tokens, qBin)
	for _, a := range s.StartArgs {
		qa, err := QuoteSystemdArg(a)
		if err != nil {
			return "", err
		}
		tokens = append(tokens, qa)
	}

	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=Harmony MCP User Service\n")
	b.WriteString("After=network-online.target\n")
	b.WriteString("Wants=network-online.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	b.WriteString("ExecStart=" + strings.Join(tokens, " ") + "\n")
	if s.WorkingDir != "" {
		wd, err := escapeSystemdPath(s.WorkingDir)
		if err != nil {
			return "", err
		}
		b.WriteString("WorkingDirectory=" + wd + "\n")
	}
	if s.PathEnv != "" {
		envVal, err := QuoteSystemdEnv("PATH", s.PathEnv)
		if err != nil {
			return "", err
		}
		b.WriteString("Environment=" + envVal + "\n")
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=3\n")
	b.WriteString("StandardOutput=journal\n")
	b.WriteString("StandardError=journal\n\n")
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String(), nil
}

func xmlEscapeString(s string) (string, error) {
	if err := rejectControlChars("xml value", s); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// RenderLaunchdPlist generates a clean macOS LaunchAgent property list (~/Library/LaunchAgents/com.harmony.mcp.plist).
func RenderLaunchdPlist(spec Spec) (string, error) {
	if err := ValidateSpec(spec); err != nil {
		return "", err
	}
	s := spec.withDefaults()

	escLabel, err := xmlEscapeString(s.LaunchLabel)
	if err != nil {
		return "", err
	}

	allArgs := make([]string, 0, 1+len(s.StartArgs))
	allArgs = append(allArgs, s.BinaryPath)
	allArgs = append(allArgs, s.StartArgs...)

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")
	b.WriteString("  <key>Label</key>\n")
	b.WriteString("  <string>" + escLabel + "</string>\n")
	b.WriteString("  <key>ProgramArguments</key>\n")
	b.WriteString("  <array>\n")
	for _, arg := range allArgs {
		escArg, err := xmlEscapeString(arg)
		if err != nil {
			return "", err
		}
		b.WriteString("    <string>" + escArg + "</string>\n")
	}
	b.WriteString("  </array>\n")
	b.WriteString("  <key>RunAtLoad</key>\n")
	b.WriteString("  <true/>\n")
	b.WriteString("  <key>KeepAlive</key>\n")
	b.WriteString("  <dict>\n")
	b.WriteString("    <key>SuccessfulExit</key>\n")
	b.WriteString("    <false/>\n")
	b.WriteString("  </dict>\n")
	b.WriteString("  <key>ThrottleInterval</key>\n")
	b.WriteString("  <integer>3</integer>\n")
	b.WriteString("  <key>ProcessType</key>\n")
	b.WriteString("  <string>Background</string>\n")
	if s.PathEnv != "" {
		escPath, err := xmlEscapeString(s.PathEnv)
		if err != nil {
			return "", err
		}
		b.WriteString("  <key>EnvironmentVariables</key>\n")
		b.WriteString("  <dict>\n")
		b.WriteString("    <key>PATH</key>\n")
		b.WriteString("    <string>" + escPath + "</string>\n")
		b.WriteString("  </dict>\n")
	}
	if s.WorkingDir != "" {
		escWD, err := xmlEscapeString(s.WorkingDir)
		if err != nil {
			return "", err
		}
		b.WriteString("  <key>WorkingDirectory</key>\n")
		b.WriteString("  <string>" + escWD + "</string>\n")
	}
	if s.LogDir != "" {
		outLog, err := xmlEscapeString(filepath.ToSlash(filepath.Join(s.LogDir, s.ServiceName+".out.log")))
		if err != nil {
			return "", err
		}
		errLog, err := xmlEscapeString(filepath.ToSlash(filepath.Join(s.LogDir, s.ServiceName+".err.log")))
		if err != nil {
			return "", err
		}
		b.WriteString("  <key>StandardOutPath</key>\n")
		b.WriteString("  <string>" + outLog + "</string>\n")
		b.WriteString("  <key>StandardErrorPath</key>\n")
		b.WriteString("  <string>" + errLog + "</string>\n")
	}
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String(), nil
}

// QuoteWindowsCommandLineArg escapes a single argument according to Windows CommandLineToArgvW rules
// (used by CreateProcessW / Task Scheduler <Arguments> with no cmd.exe shell involvement).
func QuoteWindowsCommandLineArg(arg string) (string, error) {
	if err := rejectControlChars("windows arg", arg); err != nil {
		return "", err
	}
	if arg == "" {
		return `""`, nil
	}
	needsQuote := false
	for i := 0; i < len(arg); i++ {
		if arg[i] == ' ' || arg[i] == '\t' || arg[i] == '"' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return arg, nil
	}
	var b strings.Builder
	b.Grow(len(arg) + 8)
	b.WriteByte('"')
	backslashes := 0
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			backslashes++
		case '"':
			for j := 0; j < backslashes*2+1; j++ {
				b.WriteByte('\\')
			}
			b.WriteByte('"')
			backslashes = 0
		default:
			for j := 0; j < backslashes; j++ {
				b.WriteByte('\\')
			}
			backslashes = 0
			b.WriteByte(arg[i])
		}
	}
	for j := 0; j < backslashes*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String(), nil
}

// RenderWindowsTaskXML generates a least-privilege (no UAC/admin) Windows Task Scheduler XML definition.
func RenderWindowsTaskXML(spec Spec) (string, error) {
	if err := ValidateSpec(spec); err != nil {
		return "", err
	}
	s := spec.withDefaults()

	escCmd, err := xmlEscapeString(s.BinaryPath)
	if err != nil {
		return "", err
	}
	quotedArgs := make([]string, 0, len(s.StartArgs))
	for _, a := range s.StartArgs {
		qa, err := QuoteWindowsCommandLineArg(a)
		if err != nil {
			return "", err
		}
		quotedArgs = append(quotedArgs, qa)
	}
	escArgs, err := xmlEscapeString(strings.Join(quotedArgs, " "))
	if err != nil {
		return "", err
	}
	var escUser string
	if strings.TrimSpace(s.UserID) != "" {
		escUser, err = xmlEscapeString(strings.TrimSpace(s.UserID))
		if err != nil {
			return "", err
		}
	}

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">` + "\n")
	b.WriteString("  <RegistrationInfo>\n")
	b.WriteString("    <Description>Harmony MCP user-level background service</Description>\n")
	b.WriteString("  </RegistrationInfo>\n")
	b.WriteString("  <Triggers>\n")
	b.WriteString("    <LogonTrigger>\n")
	b.WriteString("      <Enabled>true</Enabled>\n")
	if escUser != "" {
		b.WriteString("      <UserId>" + escUser + "</UserId>\n")
	}
	b.WriteString("    </LogonTrigger>\n")
	b.WriteString("  </Triggers>\n")
	b.WriteString("  <Principals>\n")
	b.WriteString(`    <Principal id="Author">` + "\n")
	if escUser != "" {
		b.WriteString("      <UserId>" + escUser + "</UserId>\n")
	}
	b.WriteString("      <LogonType>InteractiveToken</LogonType>\n")
	b.WriteString("      <RunLevel>LeastPrivilege</RunLevel>\n")
	b.WriteString("    </Principal>\n")
	b.WriteString("  </Principals>\n")
	b.WriteString("  <Settings>\n")
	b.WriteString("    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>\n")
	b.WriteString("    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>\n")
	b.WriteString("    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>\n")
	b.WriteString("    <AllowHardTerminate>true</AllowHardTerminate>\n")
	b.WriteString("    <StartWhenAvailable>true</StartWhenAvailable>\n")
	b.WriteString("    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>\n")
	b.WriteString("    <AllowStartOnDemand>true</AllowStartOnDemand>\n")
	b.WriteString("    <Enabled>true</Enabled>\n")
	b.WriteString("    <Hidden>false</Hidden>\n")
	b.WriteString("    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>\n")
	b.WriteString("    <RestartOnFailure>\n")
	b.WriteString("      <Interval>PT1M</Interval>\n")
	b.WriteString("      <Count>3</Count>\n")
	b.WriteString("    </RestartOnFailure>\n")
	b.WriteString("  </Settings>\n")
	b.WriteString(`  <Actions Context="Author">` + "\n")
	b.WriteString("    <Exec>\n")
	b.WriteString("      <Command>" + escCmd + "</Command>\n")
	b.WriteString("      <Arguments>" + escArgs + "</Arguments>\n")
	if s.WorkingDir != "" {
		escWD, err := xmlEscapeString(s.WorkingDir)
		if err != nil {
			return "", err
		}
		b.WriteString("      <WorkingDirectory>" + escWD + "</WorkingDirectory>\n")
	}
	b.WriteString("    </Exec>\n")
	b.WriteString("  </Actions>\n")
	b.WriteString("</Task>\n")
	return b.String(), nil
}

// QuoteWindowsCmdArg safely quotes a token for a Windows .cmd startup script running with
// `setlocal DisableDelayedExpansion`. It fails closed on double quotes and control characters,
// escapes '%' as '%%', doubles any trailing backslashes so Win32 CommandLineToArgvW does not
// treat `\"` as an escaped quote, and wraps the token in double quotes so cmd.exe shell operators
// (&, |, <, >, ^, (, )) remain strictly literal.
func QuoteWindowsCmdArg(arg string) (string, error) {
	if err := rejectControlChars("windows cmd arg", arg); err != nil {
		return "", err
	}
	if strings.ContainsRune(arg, '"') {
		return "", fmt.Errorf("windows startup script argument must not contain double quotes")
	}
	escaped := strings.ReplaceAll(arg, "%", "%%")
	trailingBS := 0
	for i := len(escaped) - 1; i >= 0 && escaped[i] == '\\'; i-- {
		trailingBS++
	}
	if trailingBS > 0 {
		escaped += strings.Repeat(`\`, trailingBS)
	}
	return `"` + escaped + `"`, nil
}

// quoteWindowsCmdDir quotes a directory path for cmd.exe's internal `start /D "<dir>"` option
// (parsed by cmd.exe rather than CommandLineToArgvW, so root paths like `C:\` must not double `\`).
func quoteWindowsCmdDir(dir string) (string, error) {
	if err := rejectControlChars("windows cmd working directory", dir); err != nil {
		return "", err
	}
	if strings.ContainsRune(dir, '"') {
		return "", fmt.Errorf("windows startup script working directory must not contain double quotes")
	}
	return `"` + strings.ReplaceAll(dir, "%", "%%") + `"`, nil
}

// RenderWindowsStartupScript generates a user-only Windows Startup folder (.cmd) launcher script.
func RenderWindowsStartupScript(spec Spec) (string, error) {
	if err := ValidateSpec(spec); err != nil {
		return "", err
	}
	s := spec.withDefaults()

	qBin, err := QuoteWindowsCmdArg(s.BinaryPath)
	if err != nil {
		return "", err
	}
	tokens := make([]string, 0, len(s.StartArgs))
	for _, a := range s.StartArgs {
		qa, err := QuoteWindowsCmdArg(a)
		if err != nil {
			return "", err
		}
		tokens = append(tokens, qa)
	}

	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("setlocal DisableDelayedExpansion\r\n")
	if s.PathEnv != "" {
		if strings.ContainsRune(s.PathEnv, '"') {
			return "", fmt.Errorf("windows startup script PATH must not contain double quotes")
		}
		b.WriteString(`set "PATH=` + strings.ReplaceAll(s.PathEnv, "%", "%%") + `"` + "\r\n")
	}
	startLine := `start "" /B`
	if s.WorkingDir != "" {
		qWD, err := quoteWindowsCmdDir(s.WorkingDir)
		if err != nil {
			return "", err
		}
		startLine += " /D " + qWD
	}
	startLine += " " + qBin
	if len(tokens) > 0 {
		startLine += " " + strings.Join(tokens, " ")
	}
	b.WriteString(startLine + "\r\n")
	b.WriteString("endlocal\r\n")
	return b.String(), nil
}
