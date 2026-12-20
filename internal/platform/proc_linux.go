//go:build linux

package platform

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

func fillUnixSystemInfo(info *SystemInfo) {
	if f, err := os.Open("/proc/meminfo"); err == nil {
		info.TotalMemoryMB, info.AvailMemoryMB = ParseProcMemInfo(f)
		_ = f.Close()
	}
	if f, err := os.Open("/proc/uptime"); err == nil {
		info.UptimeSeconds = ParseProcUptime(f)
		_ = f.Close()
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil && st.Bsize > 0 {
		totalBytes := float64(st.Blocks) * float64(st.Bsize)
		freeBytes := float64(st.Bavail) * float64(st.Bsize)
		info.Disks = append(info.Disks, DiskInfo{
			Path:    "/",
			TotalGB: math.Round(totalBytes/(1024*1024*1024)*10) / 10,
			FreeGB:  math.Round(freeBytes/(1024*1024*1024)*10) / 10,
		})
	}
}

func listProcessesUnix(filter string) ([]ProcessInfo, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	filterLow := strings.ToLower(strings.TrimSpace(filter))
	var out []ProcessInfo
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid64, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil || pid64 == 0 {
			continue
		}
		f, err := os.Open(filepath.Join("/proc", entry.Name(), "status"))
		if err != nil {
			continue
		}
		p, ok := ParseProcStatus(f, uint32(pid64))
		_ = f.Close()
		if !ok {
			continue
		}
		if filterLow == "" || strings.Contains(strings.ToLower(p.Name), filterLow) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MemMB != out[j].MemMB {
			return out[i].MemMB > out[j].MemMB
		}
		return out[i].PID < out[j].PID
	})
	return out, nil
}
