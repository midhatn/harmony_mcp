//go:build windows

package platform

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	shcore = windows.NewLazySystemDLL("shcore.dll")

	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")
	procMonitorFromWindow   = user32.NewProc("MonitorFromWindow")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procGetDC               = user32.NewProc("GetDC")
	procReleaseDC           = user32.NewProc("ReleaseDC")
	procPrintWindow         = user32.NewProc("PrintWindow")
	procGetWindowRect       = user32.NewProc("GetWindowRect")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")

	procGetDpiForMonitor = shcore.NewProc("GetDpiForMonitor")
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	srcCopy                 = 0x00CC0020
	captureBlt              = 0x40000000
	biRGB                   = 0
	dibRGBColors            = 0
	monitorInfoPrimary      = 1
	monitorDefaultToNearest = 2
	mdtEffectiveDPI         = 0
	pwRenderFull            = 0x00000002
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type monitorInfoExW struct {
	Size    uint32
	Monitor winRect
	Work    winRect
	Flags   uint32
	Device  [32]uint16
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

const (
	maxGDICaptureDim    = 16384
	maxGDICapturePixels = 64 * 1024 * 1024
)

type enumMonitorsState struct {
	displays []DisplayInfo
}

var (
	enumMonitorsOnce   sync.Once
	enumMonitorsCB     uintptr
	enumMonitorsNextID atomic.Uintptr
	enumMonitorsStates sync.Map // map[uintptr]*enumMonitorsState
)

func getEnumMonitorsCallback() uintptr {
	enumMonitorsOnce.Do(func() {
		enumMonitorsCB = syscall.NewCallback(enumMonitorsProc)
	})
	return enumMonitorsCB
}

func enumMonitorsProc(hMon uintptr, _ uintptr, _ uintptr, dwData uintptr) uintptr {
	v, ok := enumMonitorsStates.Load(dwData)
	if !ok {
		return 1
	}
	st := v.(*enumMonitorsState)
	var mi monitorInfoExW
	mi.Size = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
		scale := 1.0
		if procGetDpiForMonitor.Find() == nil {
			var dpiX, dpiY uint32
			hr, _, _ := procGetDpiForMonitor.Call(hMon, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY)))
			if hr == 0 && dpiX > 0 {
				scale = math.Round(float64(dpiX)/96.0*100) / 100
			}
		}
		st.displays = append(st.displays, DisplayInfo{
			Index:       len(st.displays),
			Name:        windows.UTF16ToString(mi.Device[:]),
			Primary:     (mi.Flags & monitorInfoPrimary) != 0,
			X:           int(mi.Monitor.Left),
			Y:           int(mi.Monitor.Top),
			Width:       int(mi.Monitor.Right - mi.Monitor.Left),
			Height:      int(mi.Monitor.Bottom - mi.Monitor.Top),
			ScaleFactor: scale,
		})
	}
	return 1
}

// ListDisplays enumerates all connected Windows monitors with physical bounds and DPI scale factors.
// Results are cached briefly and enumeration uses a single package-level callback via sync.Once
// to avoid leaking permanent Go runtime callback slots.
func (b *windowsBackend) ListDisplays(_ context.Context) ([]DisplayInfo, error) {
	const displayCacheTTL = 2 * time.Second
	b.displayMu.Lock()
	defer b.displayMu.Unlock()
	if len(b.displays) > 0 && time.Since(b.displaysAt) < displayCacheTTL {
		return append([]DisplayInfo(nil), b.displays...), nil
	}

	st := &enumMonitorsState{}
	token := enumMonitorsNextID.Add(1)
	enumMonitorsStates.Store(token, st)
	defer enumMonitorsStates.Delete(token)

	procEnumDisplayMonitors.Call(0, 0, getEnumMonitorsCallback(), token)
	displays := st.displays
	if len(displays) == 0 {
		return nil, errors.New("no displays found")
	}
	// Guarantee primary monitor is always Index 0 regardless of EnumDisplayMonitors order.
	for i := range displays {
		if displays[i].Primary && i != 0 {
			displays[0], displays[i] = displays[i], displays[0]
			break
		}
	}
	for i := range displays {
		displays[i].Index = i
	}
	b.displays = append([]DisplayInfo(nil), displays...)
	b.displaysAt = time.Now()
	return displays, nil
}

// CaptureScreen captures a display, virtual desktop, region, or window and runs the
// post-capture vision pipeline (32px alignment / target_tokens, dHash dedup, post-downscale SoM, JPEG).
func (b *windowsBackend) CaptureScreen(ctx context.Context, opts ScreenCaptureOptions) (*ScreenCaptureResult, error) {
	var srcX, srcY, srcW, srcH int
	var img *image.RGBA
	var err error

	if opts.WindowHandle != 0 {
		var r winRect
		if ok, _, _ := procGetWindowRect.Call(uintptr(opts.WindowHandle), uintptr(unsafe.Pointer(&r))); ok == 0 {
			return nil, fmt.Errorf("invalid window handle %d", opts.WindowHandle)
		}
		srcX, srcY = int(r.Left), int(r.Top)
		srcW, srcH = int(r.Right-r.Left), int(r.Bottom-r.Top)
		if srcW <= 0 || srcH <= 0 {
			return nil, errors.New("window has zero dimensions (it may be minimized)")
		}
		img, err = captureWindowGDI(uintptr(opts.WindowHandle), srcW, srcH)
		if err != nil {
			// Fallback to desktop BitBlt over the window's rectangle.
			img, err = captureDesktopGDI(srcX, srcY, srcW, srcH)
		}
	} else if opts.RegionW > 0 && opts.RegionH > 0 {
		srcX, srcY, srcW, srcH = opts.RegionX, opts.RegionY, opts.RegionW, opts.RegionH
		img, err = captureDesktopGDI(srcX, srcY, srcW, srcH)
	} else if opts.DisplayIndex == -2 {
		// Monitor containing the active foreground window (fallback to primary monitor 0).
		captured := false
		if fg, _, _ := procGetForegroundWindow.Call(); fg != 0 {
			if hMon, _, _ := procMonitorFromWindow.Call(fg, monitorDefaultToNearest); hMon != 0 {
				var mi monitorInfoExW
				mi.Size = uint32(unsafe.Sizeof(mi))
				if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
					srcX = int(mi.Monitor.Left)
					srcY = int(mi.Monitor.Top)
					srcW = int(mi.Monitor.Right - mi.Monitor.Left)
					srcH = int(mi.Monitor.Bottom - mi.Monitor.Top)
					if srcW > 0 && srcH > 0 {
						img, err = captureDesktopGDI(srcX, srcY, srcW, srcH)
						captured = true
					}
				}
			}
		}
		if !captured {
			displays, dErr := b.ListDisplays(ctx)
			if dErr != nil {
				return nil, dErr
			}
			d := displays[0]
			srcX, srcY, srcW, srcH = d.X, d.Y, d.Width, d.Height
			img, err = captureDesktopGDI(srcX, srcY, srcW, srcH)
		}
	} else if opts.DisplayIndex < 0 {
		// Full virtual desktop across all monitors.
		srcX = getSystemMetric(smXVirtualScreen)
		srcY = getSystemMetric(smYVirtualScreen)
		srcW = getSystemMetric(smCXVirtualScreen)
		srcH = getSystemMetric(smCYVirtualScreen)
		img, err = captureDesktopGDI(srcX, srcY, srcW, srcH)
	} else {
		displays, dErr := b.ListDisplays(ctx)
		if dErr != nil {
			return nil, dErr
		}
		idx := opts.DisplayIndex
		if idx >= len(displays) {
			return nil, fmt.Errorf("display_index %d out of range (found %d displays)", idx, len(displays))
		}
		d := displays[idx]
		srcX, srcY, srcW, srcH = d.X, d.Y, d.Width, d.Height
		img, err = captureDesktopGDI(srcX, srcY, srcW, srcH)
	}

	if err != nil {
		return nil, err
	}

	return ProcessCapturedFrame(img, srcX, srcY, opts)
}

func captureDesktopGDI(x, y, w, h int) (*image.RGBA, error) {
	if w <= 0 || h <= 0 {
		return nil, errors.New("capture width and height must be > 0")
	}
	if w > maxGDICaptureDim || h > maxGDICaptureDim || int64(w)*int64(h) > maxGDICapturePixels {
		return nil, fmt.Errorf("capture dimensions %dx%d exceed maximum allowed size", w, h)
	}
	screenDC, _, err := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, fmt.Errorf("GetDC failed: %w", err)
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, err := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC failed: %w", err)
	}
	defer procDeleteDC.Call(memDC)

	hBmp, _, err := procCreateCompatibleBitmap.Call(screenDC, uintptr(w), uintptr(h))
	if hBmp == 0 {
		return nil, fmt.Errorf("CreateCompatibleBitmap failed: %w", err)
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, _ := procSelectObject.Call(memDC, hBmp)
	defer procSelectObject.Call(memDC, oldObj)

	if ok, _, err := procBitBlt.Call(
		memDC, 0, 0, uintptr(w), uintptr(h),
		screenDC, uintptr(int32(x)), uintptr(int32(y)),
		srcCopy|captureBlt,
	); ok == 0 {
		return nil, fmt.Errorf("BitBlt failed: %w", err)
	}

	return extractRGBAFromBitmap(memDC, hBmp, w, h)
}

func captureWindowGDI(hwnd uintptr, w, h int) (*image.RGBA, error) {
	screenDC, _, err := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, fmt.Errorf("GetDC failed: %w", err)
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, err := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC failed: %w", err)
	}
	defer procDeleteDC.Call(memDC)

	hBmp, _, err := procCreateCompatibleBitmap.Call(screenDC, uintptr(w), uintptr(h))
	if hBmp == 0 {
		return nil, fmt.Errorf("CreateCompatibleBitmap failed: %w", err)
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, _ := procSelectObject.Call(memDC, hBmp)
	defer procSelectObject.Call(memDC, oldObj)

	if ok, _, err := procPrintWindow.Call(hwnd, memDC, pwRenderFull); ok == 0 {
		return nil, fmt.Errorf("PrintWindow failed: %w", err)
	}
	return extractRGBAFromBitmap(memDC, hBmp, w, h)
}

func extractRGBAFromBitmap(dc, hBmp uintptr, w, h int) (*image.RGBA, error) {
	if w <= 0 || h <= 0 || w > maxGDICaptureDim || h > maxGDICaptureDim || int64(w)*int64(h) > maxGDICapturePixels {
		return nil, fmt.Errorf("capture dimensions %dx%d exceed maximum allowed size", w, h)
	}
	var bi bitmapInfo
	bi.Header.Size = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.Width = int32(w)
	bi.Header.Height = -int32(h) // negative = top-down DIB
	bi.Header.Planes = 1
	bi.Header.BitCount = 32
	bi.Header.Compression = biRGB

	raw := make([]byte, w*h*4)
	lines, _, err := procGetDIBits.Call(
		dc, hBmp, 0, uintptr(h),
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(unsafe.Pointer(&bi)),
		dibRGBColors,
	)
	if lines == 0 {
		return nil, fmt.Errorf("GetDIBits failed: %w", err)
	}

	// Convert BGRA -> RGBA in place.
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+2] = raw[i+2], raw[i]
		raw[i+3] = 255
	}

	return &image.RGBA{
		Pix:    raw,
		Stride: w * 4,
		Rect:   image.Rect(0, 0, w, h),
	}, nil
}

func getSystemMetric(index int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int(int32(r))
}
