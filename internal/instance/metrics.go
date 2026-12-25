package instance

import (
	"sync"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

// Source names reported by Metrics.Source.
const (
	SourceProcFS      = "procfs"
	SourceUnsupported = "unsupported"
)

// Metrics is a point-in-time resource reading of one instance process.
type Metrics struct {
	PID int
	// CPUPercent is the share of one core the process used between the last
	// two samples.
	CPUPercent float64
	// RAMBytes is the resident set size of the process.
	RAMBytes uint64
	// RAMMB is RAMBytes in mebibytes.
	RAMMB float64
	// CPUSeconds is the cumulative CPU time the process consumed.
	CPUSeconds float64
	// Source names where the numbers came from.
	Source string
}

// View renders the metrics for the daemon protocol.
func (m Metrics) View() api.InstanceMetrics {
	return api.InstanceMetrics{
		PID:        m.PID,
		CPUPercent: m.CPUPercent,
		RAMBytes:   m.RAMBytes,
		RAMMB:      m.RAMMB,
	}
}

// cpuTracker turns cumulative CPU time into a percentage between samples. The
// manager keeps one tracker so two instances never share a baseline.
type cpuTracker struct {
	mu    sync.Mutex
	marks map[int]cpuMark
}

type cpuMark struct {
	seconds float64
	at      time.Time
}

func newCPUTracker() *cpuTracker {
	return &cpuTracker{marks: make(map[int]cpuMark)}
}

// percent records a sample and returns the CPU share since the previous one.
// The first sample of a process reports zero.
func (t *cpuTracker) percent(pid int, seconds float64, now time.Time) float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	previous, ok := t.marks[pid]
	t.marks[pid] = cpuMark{seconds: seconds, at: now}
	if !ok {
		return 0
	}
	wall := now.Sub(previous.at).Seconds()
	if wall <= 0 {
		return 0
	}
	delta := seconds - previous.seconds
	if delta < 0 {
		return 0
	}
	return delta / wall * 100
}

// forget drops the baseline of a process that exited.
func (t *cpuTracker) forget(pid int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.marks, pid)
}
