// SPDX-License-Identifier: MIT

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Manager installs, uninstalls, and queries user-level autostart services without requiring admin/root privileges.
type Manager struct {
	env Env
}

// NewManager constructs a Manager using env.
func NewManager(env Env) *Manager {
	return &Manager{env: env}
}

// Install writes the user-level autostart definition with 0600 permissions and registers/activates it idempotently.
// When dryRun is true, no files are written and no external commands are executed.
func (m *Manager) Install(ctx context.Context, spec Spec, requestedBackend string, dryRun bool) (*InstallResult, error) {
	if err := ValidateSpec(spec); err != nil {
		return nil, err
	}
	s := spec.withDefaults()
	backend, err := ResolveBackend(m.env.goos(), requestedBackend)
	if err != nil {
		return nil, err
	}
	autoWindows := (requestedBackend == "" || strings.EqualFold(strings.TrimSpace(requestedBackend), BackendAuto)) &&
		m.env.goos() == "windows"

	switch backend {
	case BackendSystemd:
		return m.installSystemd(ctx, s, dryRun)
	case BackendLaunchd:
		return m.installLaunchd(ctx, s, dryRun)
	case BackendWindowsTask:
		res, err := m.installWindowsTask(ctx, s, dryRun, autoWindows)
		if err != nil {
			return nil, err
		}
		return res, nil
	case BackendWindowsStartup:
		return m.installWindowsStartup(s, dryRun)
	default:
		return nil, fmt.Errorf("unsupported service backend %q", backend)
	}
}

// Uninstall idempotently stops/unregisters and removes the user-level autostart service.
func (m *Manager) Uninstall(ctx context.Context, spec Spec, requestedBackend string) (*Status, error) {
	s := spec.withDefaults()
	backend, err := ResolveBackend(m.env.goos(), requestedBackend)
	if err != nil {
		return nil, err
	}
	autoWindows := (requestedBackend == "" || strings.EqualFold(strings.TrimSpace(requestedBackend), BackendAuto)) &&
		m.env.goos() == "windows"

	switch backend {
	case BackendSystemd:
		return m.uninstallSystemd(ctx, s)
	case BackendLaunchd:
		return m.uninstallLaunchd(ctx, s)
	case BackendWindowsTask:
		st, err := m.uninstallWindowsTask(ctx, s)
		if err != nil {
			return nil, err
		}
		if autoWindows {
			// Also remove fallback Startup script if a previous auto install fell back to it.
			_, _ = m.uninstallWindowsStartup(s)
		}
		return st, nil
	case BackendWindowsStartup:
		return m.uninstallWindowsStartup(s)
	default:
		return nil, fmt.Errorf("unsupported service backend %q", backend)
	}
}

// Status checks whether the user-level autostart service is installed, enabled, and currently active.
func (m *Manager) Status(ctx context.Context, spec Spec, requestedBackend string) (*Status, error) {
	s := spec.withDefaults()
	backend, err := ResolveBackend(m.env.goos(), requestedBackend)
	if err != nil {
		return nil, err
	}
	autoWindows := (requestedBackend == "" || strings.EqualFold(strings.TrimSpace(requestedBackend), BackendAuto)) &&
		m.env.goos() == "windows"

	switch backend {
	case BackendSystemd:
		return m.statusSystemd(ctx, s)
	case BackendLaunchd:
		return m.statusLaunchd(ctx, s)
	case BackendWindowsTask:
		st, err := m.statusWindowsTask(ctx, s)
		if err != nil {
			return nil, err
		}
		if autoWindows && !st.Installed {
			if startupSt, sErr := m.statusWindowsStartup(s); sErr == nil && startupSt.Installed {
				return startupSt, nil
			}
		}
		return st, nil
	case BackendWindowsStartup:
		return m.statusWindowsStartup(s)
	default:
		return nil, fmt.Errorf("unsupported service backend %q", backend)
	}
}

func writeFilePrivate(path string, content []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create service directory %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".harmony-mcp-svc-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp service file in %q: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp service file: %w", err)
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp service file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp service file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("install service file %q: %w", path, err)
	}
	cleanup = false
	_ = os.Chmod(path, 0o600)
	return nil
}

func removeFileIdempotent(path string) error {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (m *Manager) installSystemd(ctx context.Context, s Spec, dryRun bool) (*InstallResult, error) {
	unitPath, err := SystemdUnitPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	rendered, err := RenderSystemdUnit(s)
	if err != nil {
		return nil, err
	}
	res := &InstallResult{
		Backend:  BackendSystemd,
		UnitPath: unitPath,
		DryRun:   dryRun,
		Rendered: rendered,
	}
	if dryRun {
		return res, nil
	}
	if err := writeFilePrivate(unitPath, []byte(rendered)); err != nil {
		return nil, err
	}

	unitName := s.ServiceName + ".service"
	r := m.env.runner()
	if _, stderr, err := r.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("systemctl --user daemon-reload failed (%s); run 'systemctl --user daemon-reload && systemctl --user enable %s && systemctl --user restart %s' in a login session", firstNonEmpty(strings.TrimSpace(stderr), err.Error()), unitName, unitName))
		return res, nil
	}
	if _, stderr, err := r.Run(ctx, "systemctl", "--user", "enable", unitName); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("systemctl --user enable %s failed (%s); unit file is installed at %s", unitName, firstNonEmpty(strings.TrimSpace(stderr), err.Error()), unitPath))
		return res, nil
	}
	// Use restart (not enable --now) so re-installing with updated flags or binary immediately reloads an already-active daemon.
	if _, stderr, err := r.Run(ctx, "systemctl", "--user", "restart", unitName); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("systemctl --user restart %s failed (%s); unit file is installed at %s", unitName, firstNonEmpty(strings.TrimSpace(stderr), err.Error()), unitPath))
		return res, nil
	}
	res.Activated = true
	return res, nil
}

func (m *Manager) uninstallSystemd(ctx context.Context, s Spec) (*Status, error) {
	unitPath, err := SystemdUnitPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	unitName := s.ServiceName + ".service"
	r := m.env.runner()
	_, _, _ = r.Run(ctx, "systemctl", "--user", "disable", "--now", unitName)
	if err := removeFileIdempotent(unitPath); err != nil {
		return nil, fmt.Errorf("remove systemd unit %q: %w", unitPath, err)
	}
	_, _, _ = r.Run(ctx, "systemctl", "--user", "daemon-reload")
	return &Status{
		Backend:   BackendSystemd,
		Installed: false,
		Running:   false,
		Enabled:   false,
		UnitPath:  unitPath,
		Detail:    "uninstalled",
	}, nil
}

func (m *Manager) statusSystemd(ctx context.Context, s Spec) (*Status, error) {
	unitPath, err := SystemdUnitPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	st := &Status{
		Backend:   BackendSystemd,
		Installed: fileExists(unitPath),
		UnitPath:  unitPath,
	}
	if !st.Installed {
		st.Detail = "not installed"
		return st, nil
	}
	unitName := s.ServiceName + ".service"
	r := m.env.runner()
	actOut, actErrStr, actErr := r.Run(ctx, "systemctl", "--user", "is-active", unitName)
	enOut, _, enErr := r.Run(ctx, "systemctl", "--user", "is-enabled", unitName)
	activeState := strings.TrimSpace(actOut)
	enabledState := strings.TrimSpace(enOut)
	st.Running = actErr == nil && activeState == "active"
	st.Enabled = enErr == nil && (enabledState == "enabled" || enabledState == "static")
	switch {
	case activeState != "":
		st.Detail = fmt.Sprintf("active=%s, enabled=%s", activeState, firstNonEmpty(enabledState, "unknown"))
	case strings.TrimSpace(actErrStr) != "":
		st.Detail = strings.TrimSpace(actErrStr)
	case actErr != nil:
		st.Detail = actErr.Error()
	default:
		st.Detail = "installed"
	}
	return st, nil
}

func (m *Manager) launchdDomain() string {
	uid := m.env.UID
	if uid < 0 {
		uid = 0
	}
	return "gui/" + strconv.Itoa(uid)
}

func (m *Manager) installLaunchd(ctx context.Context, s Spec, dryRun bool) (*InstallResult, error) {
	plistPath, err := LaunchdPlistPath(m.env, s.LaunchLabel)
	if err != nil {
		return nil, err
	}
	if s.LogDir == "" && m.env.HomeDir != "" {
		s.LogDir = filepath.Join(m.env.HomeDir, "Library", "Logs")
	}
	rendered, err := RenderLaunchdPlist(s)
	if err != nil {
		return nil, err
	}
	res := &InstallResult{
		Backend:  BackendLaunchd,
		UnitPath: plistPath,
		DryRun:   dryRun,
		Rendered: rendered,
	}
	if dryRun {
		return res, nil
	}
	if s.LogDir != "" {
		_ = os.MkdirAll(s.LogDir, 0o700)
	}
	if err := writeFilePrivate(plistPath, []byte(rendered)); err != nil {
		return nil, err
	}

	domain := m.launchdDomain()
	r := m.env.runner()
	// Best-effort unload prior instance so re-install is idempotent.
	_, _, _ = r.Run(ctx, "launchctl", "bootout", domain, plistPath)
	if _, stderr, err := r.Run(ctx, "launchctl", "bootstrap", domain, plistPath); err != nil {
		// Fallback to legacy launchctl load -w if bootstrap fails outside a GUI domain.
		if _, loadErrStr, loadErr := r.Run(ctx, "launchctl", "load", "-w", plistPath); loadErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("launchctl bootstrap failed (%s) and load fallback failed (%s); plist installed at %s",
				firstNonEmpty(strings.TrimSpace(stderr), err.Error()),
				firstNonEmpty(strings.TrimSpace(loadErrStr), loadErr.Error()),
				plistPath))
			return res, nil
		}
	}
	res.Activated = true
	return res, nil
}

func (m *Manager) uninstallLaunchd(ctx context.Context, s Spec) (*Status, error) {
	plistPath, err := LaunchdPlistPath(m.env, s.LaunchLabel)
	if err != nil {
		return nil, err
	}
	r := m.env.runner()
	if _, _, err := r.Run(ctx, "launchctl", "bootout", m.launchdDomain(), plistPath); err != nil {
		// Fallback to legacy launchctl unload -w when bootout fails (e.g., unit loaded via load -w).
		_, _, _ = r.Run(ctx, "launchctl", "unload", "-w", plistPath)
	}
	if err := removeFileIdempotent(plistPath); err != nil {
		return nil, fmt.Errorf("remove launchd plist %q: %w", plistPath, err)
	}
	return &Status{
		Backend:   BackendLaunchd,
		Installed: false,
		Running:   false,
		Enabled:   false,
		UnitPath:  plistPath,
		Detail:    "uninstalled",
	}, nil
}

func (m *Manager) statusLaunchd(ctx context.Context, s Spec) (*Status, error) {
	plistPath, err := LaunchdPlistPath(m.env, s.LaunchLabel)
	if err != nil {
		return nil, err
	}
	st := &Status{
		Backend:   BackendLaunchd,
		Installed: fileExists(plistPath),
		UnitPath:  plistPath,
	}
	if !st.Installed {
		st.Detail = "not installed"
		return st, nil
	}
	st.Enabled = true
	r := m.env.runner()
	target := m.launchdDomain() + "/" + s.LaunchLabel
	out, stderr, err := r.Run(ctx, "launchctl", "print", target)
	if err != nil {
		st.Detail = firstNonEmpty(strings.TrimSpace(stderr), "loaded state unavailable")
		return st, nil
	}
	st.Running = strings.Contains(out, "state = running")
	if st.Running {
		st.Detail = "running"
	} else {
		st.Detail = "loaded (idle)"
	}
	return st, nil
}

func (m *Manager) installWindowsTask(ctx context.Context, s Spec, dryRun, allowStartupFallback bool) (*InstallResult, error) {
	xmlPath, err := WindowsTaskXMLPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(s.UserID) == "" && strings.TrimSpace(m.env.Username) != "" {
		s.UserID = strings.TrimSpace(m.env.Username)
	}
	rendered, err := RenderWindowsTaskXML(s)
	if err != nil {
		return nil, err
	}
	res := &InstallResult{
		Backend:  BackendWindowsTask,
		UnitPath: xmlPath,
		DryRun:   dryRun,
		Rendered: rendered,
	}
	if dryRun {
		return res, nil
	}
	if err := writeFilePrivate(xmlPath, []byte(rendered)); err != nil {
		return nil, err
	}

	r := m.env.runner()
	if _, stderr, err := r.Run(ctx, "schtasks", "/Create", "/TN", s.TaskName, "/XML", xmlPath, "/F"); err != nil {
		if allowStartupFallback {
			_ = removeFileIdempotent(xmlPath)
			fbRes, fbErr := m.installWindowsStartup(s, false)
			if fbErr != nil {
				return nil, fmt.Errorf("schtasks failed (%s) and Startup fallback failed: %w", firstNonEmpty(strings.TrimSpace(stderr), err.Error()), fbErr)
			}
			fbRes.Warnings = append(fbRes.Warnings, fmt.Sprintf("schtasks unavailable without elevation (%s); installed user-only Startup launcher instead", firstNonEmpty(strings.TrimSpace(stderr), err.Error())))
			return fbRes, nil
		}
		return nil, fmt.Errorf("register Windows scheduled task %q: %s", s.TaskName, firstNonEmpty(strings.TrimSpace(stderr), err.Error()))
	}
	if allowStartupFallback {
		// Remove any stale Startup fallback script so Windows does not launch duplicate instances on logon.
		_, _ = m.uninstallWindowsStartup(s)
	}
	res.Activated = true
	return res, nil
}

func (m *Manager) uninstallWindowsTask(ctx context.Context, s Spec) (*Status, error) {
	xmlPath, err := WindowsTaskXMLPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	r := m.env.runner()
	_, _, _ = r.Run(ctx, "schtasks", "/Delete", "/TN", s.TaskName, "/F")
	if err := removeFileIdempotent(xmlPath); err != nil {
		return nil, fmt.Errorf("remove task XML %q: %w", xmlPath, err)
	}
	return &Status{
		Backend:   BackendWindowsTask,
		Installed: false,
		Running:   false,
		Enabled:   false,
		UnitPath:  xmlPath,
		Detail:    "uninstalled",
	}, nil
}

func (m *Manager) statusWindowsTask(ctx context.Context, s Spec) (*Status, error) {
	xmlPath, err := WindowsTaskXMLPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	r := m.env.runner()
	out, _, err := r.Run(ctx, "schtasks", "/Query", "/TN", s.TaskName, "/FO", "LIST")
	st := &Status{
		Backend:  BackendWindowsTask,
		UnitPath: xmlPath,
	}
	if err != nil {
		st.Installed = false
		st.Detail = "not installed"
		return st, nil
	}
	st.Installed = true
	st.Enabled = true
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(parts[0]))
		val := strings.ToLower(strings.TrimSpace(parts[1]))
		switch key {
		case "scheduled task state":
			if val == "disabled" {
				st.Enabled = false
			}
		case "status":
			st.Running = val == "running"
			if val == "disabled" {
				st.Enabled = false
			}
			st.Detail = "task status: " + val
		}
	}
	if st.Detail == "" {
		st.Detail = "registered"
	}
	return st, nil
}

func (m *Manager) installWindowsStartup(s Spec, dryRun bool) (*InstallResult, error) {
	scriptPath, err := WindowsStartupScriptPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	rendered, err := RenderWindowsStartupScript(s)
	if err != nil {
		return nil, err
	}
	res := &InstallResult{
		Backend:   BackendWindowsStartup,
		UnitPath:  scriptPath,
		Activated: !dryRun,
		DryRun:    dryRun,
		Rendered:  rendered,
	}
	if dryRun {
		return res, nil
	}
	if err := writeFilePrivate(scriptPath, []byte(rendered)); err != nil {
		return nil, err
	}
	return res, nil
}

func (m *Manager) uninstallWindowsStartup(s Spec) (*Status, error) {
	scriptPath, err := WindowsStartupScriptPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	if err := removeFileIdempotent(scriptPath); err != nil {
		return nil, fmt.Errorf("remove startup script %q: %w", scriptPath, err)
	}
	return &Status{
		Backend:   BackendWindowsStartup,
		Installed: false,
		Running:   false,
		Enabled:   false,
		UnitPath:  scriptPath,
		Detail:    "uninstalled",
	}, nil
}

func (m *Manager) statusWindowsStartup(s Spec) (*Status, error) {
	scriptPath, err := WindowsStartupScriptPath(m.env, s.ServiceName)
	if err != nil {
		return nil, err
	}
	installed := fileExists(scriptPath)
	detail := "not installed"
	if installed {
		detail = "startup launcher installed (runs on user logon)"
	}
	return &Status{
		Backend:   BackendWindowsStartup,
		Installed: installed,
		Running:   false,
		Enabled:   installed,
		UnitPath:  scriptPath,
		Detail:    detail,
	}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
