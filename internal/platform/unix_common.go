//go:build !windows

// SPDX-License-Identifier: Apache-2.0

package platform

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"net"
	"os"
	"os/user"
	"runtime"
	"syscall"
	"time"
)

func collectUnixSystemInfo() *SystemInfo {
	hostname, _ := os.Hostname()
	username := ""
	if u, err := user.Current(); err == nil {
		username = u.Username
	}
	wd, _ := os.Getwd()
	var ips []string
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() && ipnet.IP.To4() != nil {
				ips = append(ips, ipnet.IP.String())
			}
		}
	}
	info := &SystemInfo{
		Hostname:   hostname,
		Username:   username,
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		NumCPU:     runtime.NumCPU(),
		LocalIPs:   ips,
		WorkingDir: wd,
		Timestamp:  time.Now().UTC(),
	}
	fillUnixSystemInfo(info)
	return info
}

func killUnixProcess(pid uint32, force bool) error {
	if pid == 0 {
		return errors.New("refusing to kill PID 0")
	}
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(int(pid), sig); err != nil {
		return fmt.Errorf("kill(%d): %w", pid, err)
	}
	return nil
}

func decodePNGToRGBA(data []byte) (*image.RGBA, error) {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode captured PNG: %w", err)
	}
	if rgba, ok := img.(*image.RGBA); ok && rgba.Rect.Min.X == 0 && rgba.Rect.Min.Y == 0 {
		return rgba, nil
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst, nil
}

func cropRGBA(src *image.RGBA, x, y, w, h int) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	if x < 0 {
		w += x
		x = 0
	}
	if y < 0 {
		h += y
		y = 0
	}
	if x >= b.Dx() || y >= b.Dy() || w <= 0 || h <= 0 {
		return src
	}
	if x+w > b.Dx() {
		w = b.Dx() - x
	}
	if y+h > b.Dy() {
		h = b.Dy() - y
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), src, image.Pt(b.Min.X+x, b.Min.Y+y), draw.Src)
	return dst
}
