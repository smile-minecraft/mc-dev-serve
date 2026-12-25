//go:build linux

package instance

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// clockTicksPerSecond is USER_HZ, the unit the /proc stat fields are reported
// in. Linux exposes it as sysconf(_SC_CLK_TCK); every architecture Go supports
// uses 100.
const clockTicksPerSecond = 100

// ProcessMetrics reads the resident memory and the cumulative CPU time of pid
// from /proc/<pid>/status and /proc/<pid>/stat.
func ProcessMetrics(pid int) (Metrics, error) {
	if pid <= 0 {
		return Metrics{}, fmt.Errorf("instance: invalid pid %d", pid)
	}
	ram, err := readVmRSS(pid)
	if err != nil {
		return Metrics{}, err
	}
	seconds, err := readCPUSeconds(pid)
	if err != nil {
		return Metrics{}, err
	}
	return Metrics{
		PID:        pid,
		RAMBytes:   ram,
		RAMMB:      float64(ram) / (1024 * 1024),
		CPUSeconds: seconds,
		Source:     SourceProcFS,
	}, nil
}

// readVmRSS parses VmRSS from /proc/<pid>/status.
func readVmRSS(pid int) (uint64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			break
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("instance: parse VmRSS of %d: %w", pid, err)
		}
		return kb * 1024, nil
	}
	return 0, nil
}

// readCPUSeconds parses utime and stime from /proc/<pid>/stat.
func readCPUSeconds(pid int) (float64, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	text := string(data)
	// The command field is wrapped in parentheses and may contain spaces, so
	// the remaining fields are counted from the last closing parenthesis.
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return 0, fmt.Errorf("instance: malformed /proc/%d/stat", pid)
	}
	fields := strings.Fields(text[end+1:])
	// fields[0] is the state (field 3), so utime (field 14) is fields[11] and
	// stime (field 15) is fields[12].
	if len(fields) < 13 {
		return 0, fmt.Errorf("instance: short /proc/%d/stat", pid)
	}
	utime, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("instance: parse utime of %d: %w", pid, err)
	}
	stime, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("instance: parse stime of %d: %w", pid, err)
	}
	return float64(utime+stime) / clockTicksPerSecond, nil
}
