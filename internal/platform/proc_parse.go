package platform

import (
	"bufio"
	"io"
	"strconv"
	"strings"
)

// ParseProcMemInfo extracts total and available memory (in MB) from Linux /proc/meminfo format.
func ParseProcMemInfo(r io.Reader) (totalMB, availMB uint64) {
	var totalKB, availKB, freeKB, buffersKB, cachedKB uint64
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		val, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKB = val
		case "MemAvailable:":
			availKB = val
		case "MemFree:":
			freeKB = val
		case "Buffers:":
			buffersKB = val
		case "Cached:":
			cachedKB = val
		}
	}
	if availKB == 0 && (freeKB > 0 || buffersKB > 0 || cachedKB > 0) {
		availKB = freeKB + buffersKB + cachedKB
	}
	return totalKB / 1024, availKB / 1024
}

// ParseProcUptime parses uptime seconds from Linux /proc/uptime format.
func ParseProcUptime(r io.Reader) uint64 {
	sc := bufio.NewScanner(r)
	if !sc.Scan() {
		return 0
	}
	fields := strings.Fields(sc.Text())
	if len(fields) == 0 {
		return 0
	}
	f, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || f < 0 {
		return 0
	}
	return uint64(f)
}

// ParseProcStatus parses a single Linux /proc/<pid>/status file into a ProcessInfo record.
func ParseProcStatus(r io.Reader, pid uint32) (ProcessInfo, bool) {
	info := ProcessInfo{PID: pid}
	var gotName bool
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "Name":
			info.Name = v
			gotName = v != ""
		case "PPid":
			if n, err := strconv.ParseUint(v, 10, 32); err == nil {
				info.PPID = uint32(n)
			}
		case "VmRSS":
			fields := strings.Fields(v)
			if len(fields) > 0 {
				if kb, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
					info.MemMB = kb / 1024
				}
			}
		case "Threads":
			if n, err := strconv.ParseUint(v, 10, 32); err == nil {
				info.Threads = uint32(n)
			}
		}
	}
	return info, gotName
}
