//go:build windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	dwmapi  = windows.NewLazySystemDLL("dwmapi.dll")

	procEnumWindows              = user32.NewProc("EnumWindows")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procShowWindow               = user32.NewProc("ShowWindow")
	procIsIconic                 = user32.NewProc("IsIconic")
	procIsZoomed                 = user32.NewProc("IsZoomed")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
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

	hwndTop       = uintptr(0)
	hwndTopMost   = ^uintptr(0) // (HWND)-1
	hwndNoTopMost = ^uintptr(1) // (HWND)-2
	asfwAny       = uintptr(0xFFFFFFFF)
)

// ListWindows enumerates visible top-level desktop windows (skipping cloaked background UWP windows).
func (b *windowsBackend) ListWindows(_ context.Context, filter string) ([]WindowInfo, error) {
	fg, _, _ := procGetForegroundWindow.Call()
	filterLower := strings.ToLower(strings.TrimSpace(filter))

	var list []WindowInfo
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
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

		if filterLower != "" {
			if !strings.Contains(strings.ToLower(title), filterLower) &&
				!strings.Contains(strings.ToLower(procName), filterLower) {
				return 1
			}
		}

		var rect winRect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rect)))
		iconic, _, _ := procIsIconic.Call(hwnd)
		zoomed, _, _ := procIsZoomed.Call(hwnd)

		list = append(list, WindowInfo{
			Handle:    uint64(hwnd),
			Title:     title,
			Process:   procName,
			PID:       pid,
			X:         int(rect.Left),
			Y:         int(rect.Top),
			Width:     int(rect.Right - rect.Left),
			Height:    int(rect.Bottom - rect.Top),
			Active:    hwnd == fg,
			Minimized: iconic != 0,
			Maximized: zoomed != 0,
		})
		return 1
	})

	procEnumWindows.Call(cb, 0)
	return list, nil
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
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	case "move_resize":
		if req.Width <= 0 || req.Height <= 0 {
			return nil, errors.New("width and height must be > 0 for move_resize")
		}
		procShowWindow.Call(hwnd, swRestore)
		procSetWindowPos.Call(hwnd, hwndTop, uintptr(int32(req.X)), uintptr(int32(req.Y)), uintptr(int32(req.Width)), uintptr(int32(req.Height)), swpShowWindow)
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

	// Briefly lift via TOPMOST -> NOTOPMOST so UWP/WinUI windows reliably jump above the current app.
	procSetWindowPos.Call(hwnd, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
	procSetWindowPos.Call(hwnd, hwndNoTopMost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)
	procBringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)

	if attachedTarget {
		procAttachThreadInput.Call(curTID, targetTID, 0)
	}
	if attachedFg {
		procAttachThreadInput.Call(curTID, fgTID, 0)
	}

	// Fallback: if Windows foreground lock still blocked activation, send a quick Alt tap
	// to clear the lock timeout and retry SetForegroundWindow.
	if curFg, _, _ := procGetForegroundWindow.Call(); curFg != hwnd {
		_ = sendKeyTap(0x12, false) // VK_MENU (Alt)
		time.Sleep(25 * time.Millisecond)
		procBringWindowToTop.Call(hwnd)
		procSetForegroundWindow.Call(hwnd)
	}
}
