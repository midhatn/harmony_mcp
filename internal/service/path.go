// SPDX-License-Identifier: MIT

package service

import (
	"context"
	"os"
	"strings"
	"time"
)

const (
	loginPathStartMarker = "__HARMONY_MCP_PATH_START__"
	loginPathEndMarker   = "__HARMONY_MCP_PATH_END__"
	loginPathTimeout     = 3 * time.Second
)

// CaptureLoginPATH harvests a clean, deduplicated PATH from the user's login shell on Linux/macOS
// so headless autostart services can find user-installed toolchains (node, git, python, go, brew, cargo).
// On Windows it sanitizes and deduplicates the current user PATH without invoking a Unix shell.
func CaptureLoginPATH(ctx context.Context, goos, shellPath, fallbackPath string, runner CommandRunner) string {
	if goos == "windows" {
		return SanitizePATH(fallbackPath, ";", nil)
	}

	var extras []string
	if goos == "darwin" {
		extras = []string{"/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	} else {
		extras = []string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	}

	if runner == nil {
		runner = execRunner{}
	}

	resolvedShell := resolveSafeLoginShell(shellPath, runner)
	probeCtx, cancel := context.WithTimeout(ctx, loginPathTimeout)
	defer cancel()

	// Wrap PATH in unique sentinel markers so interactive banners from ~/.profile or ~/.zshrc are ignored.
	probeCmd := `printf '` + loginPathStartMarker + `%s` + loginPathEndMarker + `' "$PATH"`
	if strings.HasSuffix(resolvedShell, "/fish") || resolvedShell == "fish" {
		probeCmd = `printf '` + loginPathStartMarker + `%s` + loginPathEndMarker + `' (string join : -- $PATH)`
	}
	stdout, _, err := runner.Run(probeCtx, resolvedShell, "-lc", probeCmd)
	var harvested string
	if err == nil {
		if extracted, ok := extractDelimitedPATH(stdout); ok {
			harvested = extracted
		}
	}

	combined := harvested
	if fallbackPath != "" {
		if combined != "" {
			combined += ":" + fallbackPath
		} else {
			combined = fallbackPath
		}
	}
	return SanitizePATH(combined, ":", extras)
}

func resolveSafeLoginShell(shellPath string, runner CommandRunner) string {
	sh := strings.TrimSpace(shellPath)
	if sh == "" || !strings.HasPrefix(sh, "/") || rejectControlChars("SHELL", sh) != nil {
		return "/bin/sh"
	}
	// If using the live OS runner, verify the shell binary actually exists before invoking it.
	if _, isLive := runner.(execRunner); isLive {
		info, err := os.Stat(sh)
		if err != nil || info.IsDir() {
			return "/bin/sh"
		}
	}
	return sh
}

func extractDelimitedPATH(stdout string) (string, bool) {
	startIdx := strings.Index(stdout, loginPathStartMarker)
	if startIdx < 0 {
		return "", false
	}
	rest := stdout[startIdx+len(loginPathStartMarker):]
	endIdx := strings.Index(rest, loginPathEndMarker)
	if endIdx < 0 {
		return "", false
	}
	return rest[:endIdx], true
}

// SanitizePATH splits raw on sep, drops empty/unsafe entries (control chars or stray quotes on Windows),
// deduplicates while preserving order, and appends any missing entries from extras.
func SanitizePATH(raw, sep string, extras []string) string {
	if sep == "" {
		sep = ":"
	}
	seen := make(map[string]struct{})
	var out []string

	addEntry := func(entry string) {
		e := strings.TrimSpace(entry)
		if e == "" {
			return
		}
		if rejectControlChars("PATH entry", e) != nil {
			return
		}
		if sep == ";" && strings.Contains(e, `"`) {
			return
		}
		key := e
		if sep == ";" {
			key = strings.ToLower(e)
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, e)
	}

	for _, part := range strings.Split(raw, sep) {
		addEntry(part)
	}
	for _, extra := range extras {
		addEntry(extra)
	}
	return strings.Join(out, sep)
}
