//go:build windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	dwmapi  = windows.NewLazySystemDLL("dwmapi.dll")

	procEnumWindows              = user32.NewProc("EnumWindows")
	procIsWindow                 = user32.NewProc("IsWindow")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procSwitchToThisWindow       = user32.NewProc("SwitchToThisWindow")
	procShowWindow               = user32.NewProc("ShowWindow")
	procIsIconic                 = user32.NewProc("IsIconic")
	procIsZoomed                 = user32.NewProc("IsZoomed")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procGetWindowLongPtrW        = user32.NewProc("GetWindowLongPtrW")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procAttachThreadInput        = user32.NewProc("AttachThreadInput")
	procAllowSetForegroundWindow = user32.NewProc("AllowSetForegroundWindow")
	procGetCurrentThreadId       = kernel32.NewProc("GetCurrentThreadId")

	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
	procShellExecuteW         = shell32.NewProc("ShellExecuteW")
)

const (
	swMinimize = 6
	swMaximize = 3
	swRestore  = 9
	swShow     = 5

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	swpShowWindow = 0x0040
	wmClose       = 0x0010
	dwmwaCloaked  = 14

	gwlExStyle  = ^uintptr(19) // (GWL_EXSTYLE)-20
	wsExTopmost = 0x00000008

	hwndTop       = uintptr(0)
	hwndTopMost   = ^uintptr(0) // (HWND)-1
	hwndNoTopMost = ^uintptr(1) // (HWND)-2
	asfwAny       = uintptr(0xFFFFFFFF)
)

type enumWindowsState struct {
	fg          uintptr
	filterLower string
	list        []WindowInfo
}

var (
	enumWindowsOnce   sync.Once
	enumWindowsCB     uintptr
	enumWindowsNextID atomic.Uintptr
	enumWindowsStates sync.Map // map[uintptr]*enumWindowsState
)

func getEnumWindowsCallback() uintptr {
	enumWindowsOnce.Do(func() {
		enumWindowsCB = syscall.NewCallback(enumWindowsProc)
	})
	return enumWindowsCB
}

func enumWindowsProc(hwnd uintptr, lParam uintptr) uintptr {
	v, ok := enumWindowsStates.Load(lParam)
	if !ok {
		return 1
	}
	st := v.(*enumWindowsState)
	if r, _, _ := procIsWindowVisible.Call(hwnd); r == 0 {
		return 1
	}
	// Skip DWM-cloaked UWP windows that aren't actually visible on screen.
	if procDwmGetWindowAttribute.Find() == nil {
		var cloaked uint32
		hr, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked))
		if hr == 0 && cloaked != 0 {
			return 1
		}
	}

	title := getWindowTitle(hwnd)
	if title == "" {
		return 1
	}

	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	procName := queryProcessName(pid)

	if st.filterLower != "" {
		if !strings.Contains(strings.ToLower(title), st.filterLower) &&
			!strings.Contains(strings.ToLower(procName), st.filterLower) {
			return 1
		}
	}

	var rect winRect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	iconic, _, _ := procIsIconic.Call(hwnd)
	zoomed, _, _ := procIsZoomed.Call(hwnd)

	st.list = append(st.list, WindowInfo{
		Handle:    uint64(hwnd),
		Title:     title,
		Process:   procName,
		PID:       pid,
		X:         int(rect.Left),
		Y:         int(rect.Top),
		Width:     int(rect.Right - rect.Left),
		Height:    int(rect.Bottom - rect.Top),
		Active:    hwnd == st.fg,
		Minimized: iconic != 0,
		Maximized: zoomed != 0,
	})
	return 1
}

// ListWindows enumerates visible top-level desktop windows (skipping cloaked background UWP windows).
// Uses a single package-level callback registered once via sync.Once to avoid exhausting Go's
// fixed 2000-slot Windows callback table.
func (b *windowsBackend) ListWindows(_ context.Context, filter string) ([]WindowInfo, error) {
	fg, _, _ := procGetForegroundWindow.Call()
	st := &enumWindowsState{
		fg:          fg,
		filterLower: strings.ToLower(strings.TrimSpace(filter)),
	}
	token := enumWindowsNextID.Add(1)
	enumWindowsStates.Store(token, st)
	defer enumWindowsStates.Delete(token)

	procEnumWindows.Call(getEnumWindowsCallback(), token)
	return st.list, nil
}

// ManageWindow focuses, resizes, minimizes, maximizes, restores, or closes a window.
func (b *windowsBackend) ManageWindow(ctx context.Context, req WindowManageRequest) (*WindowInfo, error) {
	hwnd := uintptr(req.Handle)
	if hwnd == 0 && strings.TrimSpace(req.TitleContains) != "" {
		wins, err := b.ListWindows(ctx, req.TitleContains)
		if err != nil {
			return nil, err
		}
		if len(wins) == 0 {
			return nil, fmt.Errorf("no window found matching %q", req.TitleContains)
		}
		hwnd = uintptr(wins[0].Handle)
	}
	if hwnd == 0 {
		return nil, errors.New("either handle or title_contains is required")
	}
	if ok, _, _ := procIsWindow.Call(hwnd); ok == 0 {
		return nil, fmt.Errorf("window handle %d does not exist", hwnd)
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "focus":
		forceFocusWindow(hwnd)
	case "minimize":
		procShowWindow.Call(hwnd, swMinimize)
	case "maximize":
		procShowWindow.Call(hwnd, swMaximize)
		forceFocusWindow(hwnd)
	case "restore":
		procShowWindow.Call(hwnd, swRestore)
	case "close":
		if r, _, err := procPostMessageW.Call(hwnd, wmClose, 0, 0); r == 0 {
			return nil, fmt.Errorf("PostMessageW(WM_CLOSE) failed: %w", err)
		}
	case "move_resize":
		if req.Width <= 0 || req.Height <= 0 {
			return nil, errors.New("width and height must be > 0 for move_resize")
		}
		procShowWindow.Call(hwnd, swRestore)
		if r, _, err := procSetWindowPos.Call(hwnd, hwndTop, uintptr(int32(req.X)), uintptr(int32(req.Y)), uintptr(int32(req.Width)), uintptr(int32(req.Height)), swpShowWindow); r == 0 {
			return nil, fmt.Errorf("SetWindowPos failed: %w", err)
		}
		forceFocusWindow(hwnd)
	default:
		return nil, fmt.Errorf("unsupported window action %q", req.Action)
	}

	// Return updated snapshot if window still exists.
	var rect winRect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	fg, _, _ := procGetForegroundWindow.Call()
	iconic, _, _ := procIsIconic.Call(hwnd)
	zoomed, _, _ := procIsZoomed.Call(hwnd)
	return &WindowInfo{
		Handle:    uint64(hwnd),
		Title:     getWindowTitle(hwnd),
		Process:   queryProcessName(pid),
		PID:       pid,
		X:         int(rect.Left),
		Y:         int(rect.Top),
		Width:     int(rect.Right - rect.Left),
		Height:    int(rect.Bottom - rect.Top),
		Active:    hwnd == fg,
		Minimized: iconic != 0,
		Maximized: zoomed != 0,
	}, nil
}

// LaunchApp opens an application, executable, file, folder, or URL via ShellExecuteW.
func (b *windowsBackend) LaunchApp(_ context.Context, target, args, workingDir string) error {
	if strings.TrimSpace(target) == "" {
		return errors.New("target is required")
	}
	verbPtr, _ := windows.UTF16PtrFromString("open")
	filePtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	var argsPtr *uint16
	if args != "" {
		argsPtr, err = windows.UTF16PtrFromString(args)
		if err != nil {
			return err
		}
	}
	var dirPtr *uint16
	if workingDir != "" {
		dirPtr, err = windows.UTF16PtrFromString(workingDir)
		if err != nil {
			return err
		}
	}
	r, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		uintptr(unsafe.Pointer(argsPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		swShow,
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW(%q) failed (code %d): %w", target, r, callErr)
	}
	return nil
}

func getWindowTitle(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return strings.TrimSpace(windows.UTF16ToString(buf))
}

func queryProcessName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 512)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:size]))
}

// forceFocusWindow reliably brings hwnd to the foreground even when called from a
// background process while another application holds the Windows foreground lock.
func forceFocusWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	} else {
		procShowWindow.Call(hwnd, swShow)
	}

	procAllowSetForegroundWindow.Call(asfwAny)

	fg, _, _ := procGetForegroundWindow.Call()
	curTID, _, _ := procGetCurrentThreadId.Call()
	var fgPID, targetPID uint32
	var fgTID, targetTID uintptr
	if fg != 0 {
		fgTID, _, _ = procGetWindowThreadProcessId.Call(fg, uintptr(unsafe.Pointer(&fgPID)))
	}
	targetTID, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&targetPID)))

	attachedFg := false
	if fgTID != 0 && fgTID != curTID {
		r, _, _ := procAttachThreadInput.Call(curTID, fgTID, 1)
		attachedFg = r != 0
	}
	attachedTarget := false
	if targetTID != 0 && targetTID != curTID && targetTID != fgTID {
		r, _, _ := procAttachThreadInput.Call(curTID, targetTID, 1)
		attachedTarget = r != 0
	}

	// Check whether the window is already Always-On-Top so we never strip WS_EX_TOPMOST.
	exStyle, _, _ := procGetWindowLongPtrW.Call(hwnd, gwlExStyle)
	wasTopmost := (exStyle & wsExTopmost) != 0

	// Briefly lift via TOPMOST -> NOTOPMOST (only if not already topmost) so UWP/WinUI windows jump to front.
	procSetWindowPos.Call(hwnd, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
	if !wasTopmost {
		procSetWindowPos.Call(hwnd, hwndNoTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
	}
	procBringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)

	if attachedTarget {
		procAttachThreadInput.Call(curTID, targetTID, 0)
	}
	if attachedFg {
		procAttachThreadInput.Call(curTID, fgTID, 0)
	}

	// Fallback: use SwitchToThisWindow instead of tapping VK_MENU (Alt), which activates
	// app menus/ribbon keytips and corrupts subsequent keyboard typing.
	if curFg, _, _ := procGetForegroundWindow.Call(); curFg != hwnd {
		if procSwitchToThisWindow.Find() == nil {
			procSwitchToThisWindow.Call(hwnd, 1)
		}
		procBringWindowToTop.Call(hwnd)
		procSetForegroundWindow.Call(hwnd)
	}
}
