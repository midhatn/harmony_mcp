package platform

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

func TestComputeTargetDimensionsMobileVLM(t *testing.T) {
	// 1920x1080 with target_tokens=112 -> exact 448x256 (14x8 = 112 visual tokens).
	w, h := ComputeTargetDimensions(1920, 1080, 0, 112, true)
	if w != 448 || h != 256 {
		t.Fatalf("target_tokens=112 on 1920x1080: got %dx%d, want 448x256", w, h)
	}
	if tok := VisualTokenCount(w, h); tok != 112 {
		t.Fatalf("VisualTokenCount(448,256) = %d, want 112", tok)
	}

	// 1920x1080 with target_tokens=64 -> 320x192 (60 visual tokens <= 64, 32px aligned).
	w64, h64 := ComputeTargetDimensions(1920, 1080, 0, 64, true)
	if w64%32 != 0 || h64%32 != 0 {
		t.Fatalf("expected 32px alignment, got %dx%d", w64, h64)
	}
	if tok := VisualTokenCount(w64, h64); tok > 64 || tok < 48 {
		t.Fatalf("expected 48..64 visual tokens, got %d (%dx%d)", tok, w64, h64)
	}

	// Small 1:1 ROI zoom crop already under budget should stay 1:1 native resolution!
	zw, zh := ComputeTargetDimensions(240, 140, 0, 128, false)
	if zw != 240 || zh != 140 {
		t.Fatalf("expected small ROI crop to preserve native 240x140, got %dx%d", zw, zh)
	}

	// snap32 must NEVER violate maxW or upscale small native crops when align32=true!
	bw, bh := ComputeTargetDimensions(336, 336, 350, 121, true)
	if bw > 336 || bh > 336 || bw > 350 || bw%32 != 0 || bh%32 != 0 {
		t.Fatalf("ComputeTargetDimensions(336,336,350,121,true) = %dx%d (violated maxW/no-upscale/align32)", bw, bh)
	}
	cw, ch := ComputeTargetDimensions(1000, 500, 350, 0, true)
	if cw > 350 || cw%32 != 0 || ch%32 != 0 {
		t.Fatalf("ComputeTargetDimensions(1000,500,350,0,true) = %dx%d (exceeded maxW=350)", cw, ch)
	}
}

func TestProcessCapturedFrameDHashDedupAndSoM(t *testing.T) {
	// Create a gradient synthetic 1920x1080 frame so dHash has rich non-zero bits.
	src := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := 0; y < 1080; y++ {
		for x := 0; x < 1920; x++ {
			v := uint8(((x * 255) / 1920) ^ ((y * 127) / 1080))
			src.SetRGBA(x, y, color.RGBA{R: v, G: uint8(255 - v), B: uint8((x + y) & 0xFF), A: 255})
		}
	}

	elems := []UIElement{
		{Name: "Run Tests", ControlType: "Button", X: 200, Y: 100, Width: 180, Height: 60, CenterX: 290, CenterY: 130, Enabled: true},
		{Name: "Search", ControlType: "Edit", X: 600, Y: 100, Width: 400, Height: 50, CenterX: 800, CenterY: 125, Enabled: true},
		{Name: "Offscreen", ControlType: "Button", X: 2500, Y: 100, Width: 100, Height: 40, CenterX: 2550, CenterY: 120, Enabled: true},
	}

	res1, err := ProcessCapturedFrame(src, 0, 0, ScreenCaptureOptions{
		TargetTokens: 112,
		Align32:      true,
		Quality:      75,
		SoMElements:  elems,
	})
	if err != nil {
		t.Fatalf("ProcessCapturedFrame #1: %v", err)
	}
	if res1.ImageWidth != 448 || res1.ImageHeight != 256 || res1.VisualTokens != 112 {
		t.Fatalf("unexpected dimensions/tokens: %dx%d (%d)", res1.ImageWidth, res1.ImageHeight, res1.VisualTokens)
	}
	if len(res1.JPEG) == 0 || len(res1.FrameHash) != 16 {
		t.Fatalf("expected JPEG bytes and 16-hex dHash, got jpeg=%d hash=%q", len(res1.JPEG), res1.FrameHash)
	}
	if len(res1.SoM) != 2 {
		t.Fatalf("expected 2 visible SoM elements (excluding offscreen), got %d", len(res1.SoM))
	}
	if res1.SoM[0].ID != 1 || res1.SoM[0].Element.Name != "Run Tests" || res1.SoM[1].ID != 2 || res1.SoM[1].Element.Name != "Search" {
		t.Fatalf("unexpected SoM mapping: %+v", res1.SoM)
	}

	// Second capture with identical frame & SkipIfUnchanged=true returns unchanged with 0 JPEG bytes!
	res2, err := ProcessCapturedFrame(src, 0, 0, ScreenCaptureOptions{
		TargetTokens:    112,
		Align32:         true,
		SoMElements:     elems,
		SkipIfUnchanged: true,
		PrevFrameHash:   res1.FrameHash,
		DiffThreshold:   0,
	})
	if err != nil {
		t.Fatalf("ProcessCapturedFrame #2: %v", err)
	}
	if !res2.Unchanged || len(res2.JPEG) != 0 || res2.HammingDistance != 0 {
		t.Fatalf("expected unchanged frame with 0 JPEG bytes, got unchanged=%v jpeg=%d dist=%d", res2.Unchanged, len(res2.JPEG), res2.HammingDistance)
	}

	// Mutate frame significantly -> SkipIfUnchanged should emit a new JPEG!
	for y := 0; y < 540; y++ {
		for x := 0; x < 1920; x++ {
			src.SetRGBA(x, y, color.RGBA{R: 250, G: 250, B: 250, A: 255})
		}
	}
	res3, err := ProcessCapturedFrame(src, 0, 0, ScreenCaptureOptions{
		TargetTokens:    112,
		Align32:         true,
		SkipIfUnchanged: true,
		PrevFrameHash:   res1.FrameHash,
		DiffThreshold:   2,
	})
	if err != nil {
		t.Fatalf("ProcessCapturedFrame #3: %v", err)
	}
	if res3.Unchanged || len(res3.JPEG) == 0 {
		t.Fatalf("expected changed frame to emit new JPEG, got unchanged=%v jpeg=%d", res3.Unchanged, len(res3.JPEG))
	}
}

func TestLinuxProcParsers(t *testing.T) {
	memSample := "MemTotal:       16384000 kB\nMemFree:         2048000 kB\nMemAvailable:   10240000 kB\n"
	total, avail := ParseProcMemInfo(strings.NewReader(memSample))
	if total != 16000 || avail != 10000 {
		t.Fatalf("ParseProcMemInfo = (%d, %d), want (16000, 10000)", total, avail)
	}

	up := ParseProcUptime(strings.NewReader("12345.67 45678.90\n"))
	if up != 12345 {
		t.Fatalf("ParseProcUptime = %d, want 12345", up)
	}

	statusSample := "Name:\tpython3\nState:\tS (sleeping)\nPid:\t4242\nPPid:\t1000\nVmRSS:\t262144 kB\nThreads:\t8\n"
	p, ok := ParseProcStatus(strings.NewReader(statusSample), 4242)
	if !ok || p.Name != "python3" || p.PID != 4242 || p.PPID != 1000 || p.MemMB != 256 || p.Threads != 8 {
		t.Fatalf("ParseProcStatus unexpected result: ok=%v proc=%+v", ok, p)
	}
}
