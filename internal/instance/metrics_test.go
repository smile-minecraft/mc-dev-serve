package instance

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestProcessMetricsOfCurrentProcess(t *testing.T) {
	metrics, err := ProcessMetrics(os.Getpid())
	if err != nil {
		t.Fatalf("process metrics: %v", err)
	}
	if metrics.PID != os.Getpid() {
		t.Fatalf("pid = %d, want %d", metrics.PID, os.Getpid())
	}
	if runtime.GOOS == "linux" {
		if metrics.Source != SourceProcFS {
			t.Fatalf("source = %q, want %q", metrics.Source, SourceProcFS)
		}
		if metrics.RAMBytes == 0 {
			t.Fatal("expected a non-zero resident set size on linux")
		}
		if metrics.RAMMB <= 0 {
			t.Fatalf("ramMb = %v", metrics.RAMMB)
		}
	} else if metrics.Source != SourceUnsupported {
		t.Fatalf("source = %q, want %q", metrics.Source, SourceUnsupported)
	}
}

func TestProcessMetricsRejectsInvalidPID(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfs validation only applies on linux")
	}
	if _, err := ProcessMetrics(0); err == nil {
		t.Fatal("expected an error for pid 0")
	}
}

func TestCPUTrackerPercent(t *testing.T) {
	tracker := newCPUTracker()
	start := time.Now()
	if got := tracker.percent(4242, 1.0, start); got != 0 {
		t.Fatalf("first sample = %v, want 0", got)
	}
	// One second of CPU time over half a second of wall time is 200%.
	if got := tracker.percent(4242, 2.0, start.Add(500*time.Millisecond)); got < 199 || got > 201 {
		t.Fatalf("second sample = %v, want ~200", got)
	}
	// A counter that went backwards (a recycled pid) must not report negative.
	if got := tracker.percent(4242, 0.1, start.Add(time.Second)); got != 0 {
		t.Fatalf("regressed sample = %v, want 0", got)
	}
	tracker.forget(4242)
	if got := tracker.percent(4242, 1.0, start.Add(2*time.Second)); got != 0 {
		t.Fatalf("sample after forget = %v, want 0", got)
	}
}
