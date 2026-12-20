//go:build !windows && !linux

package platform

import (
	"bufio"
	"bytes"
	"math"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

func fillUnixSystemInfo(info *SystemInfo) {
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
	raw, err := exec.Command("ps", "-axo", "pid=,ppid=,rss=,comm=").Output()
	if err != nil {
		return nil, err
	}
	filterLow := strings.ToLower(strings.TrimSpace(filter))
	var out []ProcessInfo
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		pid, err1 := strconv.ParseUint(fields[0], 10, 32)
		ppid, err2 := strconv.ParseUint(fields[1], 10, 32)
		rssKB, err3 := strconv.ParseUint(fields[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		name := strings.Join(fields[3:], " ")
		if idx := strings.LastIndex(name, "/"); idx >= 0 && idx+1 < len(name) {
			name = name[idx+1:]
		}
		if filterLow == "" || strings.Contains(strings.ToLower(name), filterLow) {
			out = append(out, ProcessInfo{
				PID:   uint32(pid),
				PPID:  uint32(ppid),
				Name:  name,
				MemMB: rssKB / 1024,
			})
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
