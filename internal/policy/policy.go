package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/midhatn/harmony_mcp/internal/config"
)

var (
	ErrPaused      = errors.New("remote access is currently paused by the host kill-switch")
	ErrRateLimited = errors.New("rate limit exceeded; slow down tool calls")
	ErrToolDenied  = errors.New("tool is disabled or not permitted under the active policy profile")
	ErrPathDenied  = errors.New("path is not permitted under the active policy")
	ErrCmdDenied   = errors.New("command blocked by balanced safety profile")
	ErrEnvDenied   = errors.New("environment variable blocked by security policy")
)

// AuditEvent captures a single tool invocation for structured logging and UI inspection.
type AuditEvent struct {
	Timestamp  time.Time `json:"ts"`
	ClientID   string    `json:"client_id,omitempty"`
	Transport  string    `json:"transport"`
	Tool       string    `json:"tool"`
	Args       string    `json:"args,omitempty"`
	DurationMs int64     `json:"duration_ms"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
}

// Engine enforces kill-switch, permission profiles, rate limits, path rules, and audit logging.
type Engine struct {
	cfg           config.PolicyConfig
	paused        atomic.Bool
	disabledTools map[string]struct{}
	allowedPaths  []string
	deniedPaths   []string
	balancedDeny  []*regexp.Regexp

	rateMu      sync.Mutex
	rateTokens  float64
	rateLastRef time.Time

	auditMu   sync.Mutex
	auditFile *os.File
	recent    []AuditEvent
	recentCap int

	pauseCbMu     sync.RWMutex
	onPauseChange func(paused bool)
}

// New creates a new policy engine and opens the JSONL audit log (if configured).
func New(cfg config.PolicyConfig) (*Engine, error) {
	e := &Engine{
		cfg:           cfg,
		disabledTools: make(map[string]struct{}, len(cfg.DisabledTools)),
		recentCap:     200,
		rateTokens:    float64(cfg.RateLimitPerMin),
		rateLastRef:   time.Now(),
	}

	for _, t := range cfg.DisabledTools {
		e.disabledTools[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	for _, p := range cfg.AllowedPaths {
		if _, resolved, err := resolvePathWithSymlinks(p); err == nil {
			e.allowedPaths = appendUnique(e.allowedPaths, resolved)
		}
	}
	for _, p := range cfg.DeniedPaths {
		if lex, resolved, err := resolvePathWithSymlinks(p); err == nil {
			e.deniedPaths = appendUnique(e.deniedPaths, lex)
			e.deniedPaths = appendUnique(e.deniedPaths, resolved)
		}
	}

	if cfg.Profile == config.ProfileBalanced {
		e.balancedDeny = []*regexp.Regexp{
			regexp.MustCompile(`(?i)\bformat(\.com)?\s+[a-z]:`),
			regexp.MustCompile(`(?i)\bdiskpart(\.exe)?\b`),
			regexp.MustCompile(`(?i)\bbcdedit(\.exe)?\b`),
			regexp.MustCompile(`(?i)\breg(\.exe)?\s+delete\s+(hklm|hkcr|hkey_local_machine|hkey_classes_root)\\`),
			regexp.MustCompile(`(?i)\brm\b[^\n;|&]*(-[a-z]*r[a-z]*f|-[a-z]*f[a-z]*r|(-[a-z]*r\b|--recursive)[^\n;|&]*(-[a-z]*f\b|--force)|(-[a-z]*f\b|--force)[^\n;|&]*(-[a-z]*r\b|--recursive))[^\n;|&]*(\s+/(\*|\s|$|--)|\s+~(/|\s|$)|\s+\$home(/|\s|$)|\s+/(etc|usr|boot|bin|sbin|lib|var|sys|proc|dev)(/|\s|$))`),
			regexp.MustCompile(`(?i)\b(remove-item|ri|rm|del|erase|rd|rmdir)\b[^\n;|&]*(c:\\windows|c:\\program\s+files|c:\\users\\?\s*$|c:\\\s*$|c:/windows|c:/program\s+files)`),
			regexp.MustCompile(`(?i)\b(powershell|pwsh)(\.exe)?\b[^\n;|&]*\s-(e|ec|en|enc|enco|encod|encode|encoded|encodedc|encodedco|encodedcom|encodedcomm|encodedcomma|encodedcomman|encodedcommand)\b`),
			regexp.MustCompile(`(?i)(^|\s)-(encodedcommand|enc)\s+[A-Za-z0-9+/=]{8,}`),
			regexp.MustCompile(`(?i)\bdd\b[^\n;|&]*\bof=/dev/`),
			regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`),
			regexp.MustCompile(`(?i)\bvssadmin(\.exe)?\s+delete\s+shadows\b`),
			regexp.MustCompile(`(?i)\bwbadmin(\.exe)?\s+delete\b`),
			regexp.MustCompile(`(?i)\bwmic(\.exe)?\s+shadowcopy\s+delete\b`),
			regexp.MustCompile(`(?i)\bcipher(\.exe)?\s+/w:`),
		}
	}

	if cfg.AuditLogPath != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.AuditLogPath), 0o700); err != nil {
			return nil, fmt.Errorf("create audit log dir: %w", err)
		}
		f, err := os.OpenFile(cfg.AuditLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open audit log %q: %w", cfg.AuditLogPath, err)
		}
		e.auditFile = f
	}

	return e, nil
}

// Close flushes and closes the audit log file.
func (e *Engine) Close() error {
	e.auditMu.Lock()
	defer e.auditMu.Unlock()
	if e.auditFile != nil {
		err := e.auditFile.Close()
		e.auditFile = nil
		return err
	}
	return nil
}

// Profile returns the active permission profile name.
func (e *Engine) Profile() string {
	return e.cfg.Profile
}

// Config returns a copy of the policy configuration.
func (e *Engine) Config() config.PolicyConfig {
	return e.cfg
}

// Paused returns true if the kill-switch is engaged.
func (e *Engine) Paused() bool {
	return e.paused.Load()
}

// SetOnPauseChange registers a callback invoked whenever the pause kill-switch changes state.
func (e *Engine) SetOnPauseChange(fn func(paused bool)) {
	e.pauseCbMu.Lock()
	e.onPauseChange = fn
	e.pauseCbMu.Unlock()
}

// SetPaused toggles the global kill-switch and notifies listeners if the state changed.
func (e *Engine) SetPaused(p bool) {
	prev := e.paused.Swap(p)
	if prev != p {
		e.pauseCbMu.RLock()
		cb := e.onPauseChange
		e.pauseCbMu.RUnlock()
		if cb != nil {
			cb(p)
		}
	}
}

// ToolAllowed reports whether a tool is statically permitted by the active profile and disabled list.
// Tools that fail this check are neither advertised in tools/list nor callable.
func (e *Engine) ToolAllowed(toolName string, readOnly bool) bool {
	if _, disabled := e.disabledTools[strings.ToLower(toolName)]; disabled {
		return false
	}
	if e.cfg.Profile == config.ProfileReadOnly && !readOnly {
		return false
	}
	return true
}

// CheckTool verifies kill-switch, profile permissions, disabled list, and rate limit.
func (e *Engine) CheckTool(toolName string, readOnly bool) error {
	if e.paused.Load() {
		return ErrPaused
	}
	if _, disabled := e.disabledTools[strings.ToLower(toolName)]; disabled {
		return fmt.Errorf("%w: %s", ErrToolDenied, toolName)
	}
	if e.cfg.Profile == config.ProfileReadOnly && !readOnly {
		return fmt.Errorf("%w: %s requires write/exec permissions (current profile: readonly)", ErrToolDenied, toolName)
	}
	if !e.allowRate() {
		return ErrRateLimited
	}
	return nil
}

// CheckResource verifies kill-switch, profile permissions, disabled list (checking both the
// resource key and its underlying tool name), and consumes a single rate-limit token.
func (e *Engine) CheckResource(resourceName, underlyingTool string, readOnly bool) error {
	if e.paused.Load() {
		return ErrPaused
	}
	if resourceName != "" {
		if _, disabled := e.disabledTools[strings.ToLower(resourceName)]; disabled {
			return fmt.Errorf("%w: %s", ErrToolDenied, resourceName)
		}
	}
	if underlyingTool != "" {
		if _, disabled := e.disabledTools[strings.ToLower(underlyingTool)]; disabled {
			return fmt.Errorf("%w: %s", ErrToolDenied, underlyingTool)
		}
	}
	if e.cfg.Profile == config.ProfileReadOnly && !readOnly {
		return fmt.Errorf("%w: %s requires write/exec permissions (current profile: readonly)", ErrToolDenied, resourceName)
	}
	if !e.allowRate() {
		return ErrRateLimited
	}
	return nil
}

// PreCheckTool verifies kill-switch, disabled list for all provided names, and rate-limit
// availability without consuming a rate-limit token (used before lazily spawning subprocesses).
func (e *Engine) PreCheckTool(names ...string) error {
	if e.paused.Load() {
		return ErrPaused
	}
	for _, n := range names {
		if n == "" {
			continue
		}
		if _, disabled := e.disabledTools[strings.ToLower(n)]; disabled {
			return fmt.Errorf("%w: %s", ErrToolDenied, n)
		}
	}
	if !e.hasRateAvailable() {
		return ErrRateLimited
	}
	return nil
}

// CheckPath validates filesystem access against allowed_paths / denied_paths and profile rules,
// resolving symbolic links and Windows junctions (walking up to the deepest existing ancestor
// for not-yet-created paths) so symlinks cannot escape allowed_paths or reach denied_paths.
func (e *Engine) CheckPath(target string, write bool) error {
	if e.paused.Load() {
		return ErrPaused
	}
	if write && e.cfg.Profile == config.ProfileReadOnly {
		return fmt.Errorf("%w: write denied in readonly profile", ErrPathDenied)
	}
	lex, resolved, err := resolvePathWithSymlinks(target)
	if err != nil {
		return fmt.Errorf("invalid path %q: %w", target, err)
	}
	for _, denied := range e.deniedPaths {
		if pathHasPrefix(lex, denied) || pathHasPrefix(resolved, denied) {
			return fmt.Errorf("%w: %s is in denied_paths", ErrPathDenied, target)
		}
	}
	if len(e.allowedPaths) > 0 {
		ok := false
		for _, allowed := range e.allowedPaths {
			if pathHasPrefix(resolved, allowed) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("%w: %s is outside allowed_paths", ErrPathDenied, target)
		}
	}
	if write && e.cfg.Profile == config.ProfileBalanced && runtime.GOOS == "windows" {
		if winDir := os.Getenv("WINDIR"); winDir != "" {
			if winLex, winRes, err := resolvePathWithSymlinks(winDir); err == nil {
				if pathHasPrefix(lex, winLex) || pathHasPrefix(resolved, winLex) ||
					pathHasPrefix(lex, winRes) || pathHasPrefix(resolved, winRes) {
					return fmt.Errorf("%w: writes to %s blocked in balanced profile", ErrPathDenied, winDir)
				}
			}
		}
	}
	return nil
}

// CheckCommand validates a shell command against profile safety rules, testing both the raw
// command and an obfuscation-normalized form (stripping PowerShell backticks and quote splits).
func (e *Engine) CheckCommand(cmd string) error {
	if e.paused.Load() {
		return ErrPaused
	}
	if e.cfg.Profile == config.ProfileReadOnly {
		return fmt.Errorf("%w: shell execution disabled in readonly profile", ErrToolDenied)
	}
	norm := normalizeCommandForPolicy(cmd)
	for _, rx := range e.balancedDeny {
		if rx.MatchString(cmd) || (norm != cmd && rx.MatchString(norm)) {
			return fmt.Errorf("%w: matched safety rule %q", ErrCmdDenied, rx.String())
		}
	}
	return nil
}

var envKeyRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var deniedEnvKeys = map[string]struct{}{
	"BASH_ENV":          {},
	"ENV":               {},
	"PROMPT_COMMAND":    {},
	"CDPATH":            {},
	"GLOBIGNORE":        {},
	"PS4":               {},
	"SHELLOPTS":         {},
	"BASHOPTS":          {},
	"PSMODULEPATH":      {},
	"COMSPEC":           {},
	"PATH":              {},
	"PATHEXT":           {},
	"IFS":               {},
	"PYTHONSTARTUP":     {},
	"PYTHONPATH":        {},
	"PYTHONHOME":        {},
	"NODE_OPTIONS":      {},
	"PERL5OPT":          {},
	"PERL5LIB":          {},
	"RUBYOPT":           {},
	"RUBYLIB":           {},
	"JAVA_TOOL_OPTIONS": {},
	"_JAVA_OPTIONS":     {},
	"GCONV_PATH":        {},
	"HOSTALIASES":       {},
	"LOCALDOMAIN":       {},
	"RES_OPTIONS":       {},
	"ZDOTDIR":           {},
	"FPATH":             {},
}

// CheckEnv rejects invalid environment variable names and high-risk loader/shell injection keys
// (such as LD_PRELOAD, DYLD_INSERT_LIBRARIES, BASH_ENV, PSModulePath, ComSpec, PATH, PATHEXT).
func (e *Engine) CheckEnv(env map[string]string) error {
	if len(env) == 0 {
		return nil
	}
	if e.paused.Load() {
		return ErrPaused
	}
	for k, v := range env {
		if !envKeyRegex.MatchString(k) {
			return fmt.Errorf("%w: invalid environment variable name %q", ErrEnvDenied, k)
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("%w: environment variable %q contains NUL byte", ErrEnvDenied, k)
		}
		upper := strings.ToUpper(k)
		if strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") || strings.HasPrefix(upper, "BASH_FUNC_") {
			return fmt.Errorf("%w: %s cannot be overridden", ErrEnvDenied, k)
		}
		if _, blocked := deniedEnvKeys[upper]; blocked {
			return fmt.Errorf("%w: %s cannot be overridden", ErrEnvDenied, k)
		}
	}
	return nil
}

func (e *Engine) hasRateAvailable() bool {
	if e.cfg.RateLimitPerMin <= 0 {
		return true
	}
	e.rateMu.Lock()
	defer e.rateMu.Unlock()
	now := time.Now()
	elapsed := now.Sub(e.rateLastRef).Seconds()
	ratePerSec := float64(e.cfg.RateLimitPerMin) / 60.0
	tokens := e.rateTokens + elapsed*ratePerSec
	maxTokens := float64(e.cfg.RateLimitPerMin)
	if tokens > maxTokens {
		tokens = maxTokens
	}
	return tokens >= 1.0
}

func (e *Engine) allowRate() bool {
	if e.cfg.RateLimitPerMin <= 0 {
		return true
	}
	e.rateMu.Lock()
	defer e.rateMu.Unlock()

	now := time.Now()
	elapsed := now.Sub(e.rateLastRef).Seconds()
	e.rateLastRef = now

	ratePerSec := float64(e.cfg.RateLimitPerMin) / 60.0
	e.rateTokens += elapsed * ratePerSec
	maxTokens := float64(e.cfg.RateLimitPerMin)
	if e.rateTokens > maxTokens {
		e.rateTokens = maxTokens
	}
	if e.rateTokens < 1.0 {
		return false
	}
	e.rateTokens -= 1.0
	return true
}

// RecordAudit writes a secret-redacted AuditEvent to the JSONL audit log and the in-memory ring buffer.
func (e *Engine) RecordAudit(ev AuditEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.Args != "" {
		ev.Args = redactAuditArgs(ev.Tool, ev.Args)
		ev.Args = TruncateUTF8Bytes(ev.Args, 512, "...(truncated)")
	}

	e.auditMu.Lock()
	defer e.auditMu.Unlock()

	if len(e.recent) >= e.recentCap {
		copy(e.recent, e.recent[1:])
		e.recent[len(e.recent)-1] = ev
	} else {
		e.recent = append(e.recent, ev)
	}

	if e.auditFile != nil {
		if b, err := json.Marshal(ev); err == nil {
			_, _ = e.auditFile.Write(append(b, '\n'))
		}
	}
}

// TruncateUTF8Bytes truncates s so its prefix is at most maxBytes bytes while never splitting
// a multi-byte UTF-8 rune, appending suffix when truncation occurs.
func TruncateUTF8Bytes(s string, maxBytes int, suffix string) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

var (
	secretBearerRE = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	secretPEMRE    = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*`)
	secretTokenRE  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{16,}|AIza[0-9A-Za-z_-]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[0-9A-Za-z-]{10,})\b`)
	secretAssignRE = regexp.MustCompile(`(?i)\b(password|passwd|passphrase|secret|api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|auth[_-]?token)(\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,&;]+)`)
)

func redactSecretPatterns(s string) string {
	s = secretPEMRE.ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	s = secretBearerRE.ReplaceAllString(s, "$1 [REDACTED]")
	s = secretTokenRE.ReplaceAllString(s, "[REDACTED_TOKEN]")
	s = secretAssignRE.ReplaceAllString(s, "$1$2[REDACTED]")
	return s
}

func isSensitiveAuditKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, needle := range []string{
		"password", "passwd", "passphrase", "secret", "token",
		"api_key", "apikey", "authorization", "private_key",
		"credential", "cookie", "pin",
	} {
		if strings.Contains(k, needle) {
			return true
		}
	}
	return false
}

func redactJSONValue(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			if isSensitiveAuditKey(k) {
				out[k] = "[REDACTED]"
			} else {
				out[k] = redactJSONValue(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = redactJSONValue(item)
		}
		return out
	case string:
		return redactSecretPatterns(tv)
	default:
		return v
	}
}

func redactAuditArgs(toolName, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj != nil {
			switch strings.ToLower(strings.TrimSpace(toolName)) {
			case "clipboard_set":
				if _, ok := obj["text"]; ok {
					obj["text"] = "[REDACTED]"
				}
			case "keyboard_action":
				if _, ok := obj["text"]; ok {
					obj["text"] = "[REDACTED]"
				}
			case "fs_write":
				if _, ok := obj["content"]; ok {
					obj["content"] = "[REDACTED]"
				}
			case "shell_exec":
				if envMap, ok := obj["env"].(map[string]any); ok {
					redEnv := make(map[string]any, len(envMap))
					for k := range envMap {
						redEnv[k] = "[REDACTED]"
					}
					obj["env"] = redEnv
				}
			case "gui_batch":
				if actions, ok := obj["actions"].([]any); ok {
					for _, step := range actions {
						if sm, ok := step.(map[string]any); ok {
							if _, hasText := sm["text"]; hasText {
								sm["text"] = "[REDACTED]"
							}
						}
					}
				}
			}
			cleaned := redactJSONValue(obj)
			if b, err := json.Marshal(cleaned); err == nil {
				return string(b)
			}
		}
	}
	return redactSecretPatterns(raw)
}

func normalizeCommandForPolicy(cmd string) string {
	// Strip PowerShell backtick escape obfuscation (e.g. dis`kpart) and collapse
	// adjacent empty/split quotes (e.g. "disk""part" or 'rm' '-rf' '/').
	var b strings.Builder
	b.Grow(len(cmd))
	for _, r := range cmd {
		switch r {
		case '`', '"', '\'':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func appendUnique(slice []string, item string) []string {
	for _, s := range slice {
		if s == item {
			return slice
		}
	}
	return append(slice, item)
}

func resolvePathWithSymlinks(p string) (lexical, resolved string, err error) {
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return "", "", err
	}
	res, err := evalSymlinksWithAncestor(abs)
	if err != nil {
		res = abs
	}
	lexNorm := normalizeCasePath(abs)
	resNorm := normalizeCasePath(res)
	return lexNorm, resNorm, nil
}

// evalSymlinksWithAncestor resolves symlinks/junctions for abs; if abs (or trailing
// segments) does not exist yet, it walks up to the deepest existing ancestor, resolves
// symlinks on that ancestor, and re-appends the remaining relative segments.
func evalSymlinksWithAncestor(abs string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolvedParent, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, resolvedParent)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func normalizeCasePath(abs string) string {
	if runtime.GOOS == "windows" {
		abs = strings.TrimPrefix(abs, `\\?\`)
		abs = strings.ToLower(abs)
	}
	return abs
}

func normalizePath(p string) (string, error) {
	_, res, err := resolvePathWithSymlinks(p)
	return res, err
}

// RecentAudit returns up to n most recent audit events (newest last).
func (e *Engine) RecentAudit(n int) []AuditEvent {
	e.auditMu.Lock()
	defer e.auditMu.Unlock()

	if n <= 0 || n > len(e.recent) {
		n = len(e.recent)
	}
	out := make([]AuditEvent, n)
	copy(out, e.recent[len(e.recent)-n:])
	return out
}

func pathHasPrefix(path, prefix string) bool {
	if path == prefix {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(prefix, sep) {
		prefix += sep
	}
	return strings.HasPrefix(path, prefix)
}
