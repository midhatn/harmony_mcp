// SPDX-License-Identifier: Apache-2.0

package platform

import (
	"path/filepath"
	"sort"
	"strings"
)

// normalizeProcessName canonicalizes a process name for case-insensitive matching
// by trimming whitespace, taking the base filename if a path is supplied,
// lowercasing, and stripping optional trailing ".exe" or ".app" suffixes.
func normalizeProcessName(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, `/\`) {
		// Handle both POSIX '/' and Windows '\' separators consistently across OSes.
		idx := strings.LastIndexAny(s, `/\`)
		if idx >= 0 && idx+1 < len(s) {
			s = s[idx+1:]
		} else {
			s = filepath.Base(s)
		}
	}
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".exe")
	s = strings.TrimSuffix(s, ".app")
	return s
}

// buildExcludedProcessSet converts a raw ExcludeProcesses list into a normalized lookup set.
func buildExcludedProcessSet(exclude []string) map[string]struct{} {
	if len(exclude) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(exclude))
	for _, raw := range exclude {
		if norm := normalizeProcessName(raw); norm != "" {
			set[norm] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// isProcessExcluded reports whether procName matches any entry in exclude
// case-insensitively (with or without ".exe"/".app" suffixes).
func isProcessExcluded(procName string, exclude []string) bool {
	return isProcessExcludedSet(procName, buildExcludedProcessSet(exclude))
}

func isProcessExcludedSet(procName string, excludeSet map[string]struct{}) bool {
	if len(excludeSet) == 0 {
		return false
	}
	norm := normalizeProcessName(procName)
	if norm == "" {
		return false
	}
	_, ok := excludeSet[norm]
	return ok
}

func sortedExcludedNames(excludeSet map[string]struct{}) []string {
	if len(excludeSet) == 0 {
		return nil
	}
	names := make([]string, 0, len(excludeSet))
	for name := range excludeSet {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// FilterWindowsExcluding returns all windows whose Process does not match any entry in exclude.
func FilterWindowsExcluding(wins []WindowInfo, exclude []string) []WindowInfo {
	excludeSet := buildExcludedProcessSet(exclude)
	if len(excludeSet) == 0 {
		return wins
	}
	out := make([]WindowInfo, 0, len(wins))
	for _, w := range wins {
		if isProcessExcludedSet(w.Process, excludeSet) {
			continue
		}
		out = append(out, w)
	}
	return out
}
