package instance

import (
	"strings"
	"testing"
)

func TestNewQuotaDefaults(t *testing.T) {
	q, err := NewQuota(0, 0)
	if err != nil {
		t.Fatalf("default quota: %v", err)
	}
	if q.MemoryMB != DefaultMemoryMB || q.CPUs != DefaultCPUs {
		t.Fatalf("unexpected default quota: %+v", q)
	}
	if q.Xmx() != "1024M" {
		t.Fatalf("xmx = %q", q.Xmx())
	}
}

func TestNewQuotaRejectsUnboundedValues(t *testing.T) {
	cases := []struct{ memory, cpus int }{
		{-1, 1},
		{MinMemoryMB - 1, 1},
		{MaxMemoryMB + 1, 1},
		{1024, -1},
		{1024, MaxCPUs + 1},
	}
	for _, tc := range cases {
		if _, err := NewQuota(tc.memory, tc.cpus); err == nil {
			t.Fatalf("expected an error for memory=%d cpus=%d", tc.memory, tc.cpus)
		}
	}
}

func TestQuotaJVMArgsEnforceLimits(t *testing.T) {
	q, err := NewQuota(2048, 3)
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	args := q.JVMArgs()
	joined := strings.Join(args, " ")
	for _, want := range []string{"-Xmx2048M", "-Xms1024M", "-XX:ActiveProcessorCount=3"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %v", want, args)
		}
	}
}

func TestQuotaInitialHeapNeverExceedsMaximum(t *testing.T) {
	for _, memory := range []int{MinMemoryMB, 512, DefaultMemoryMB, 4096} {
		q, err := NewQuota(memory, 1)
		if err != nil {
			t.Fatalf("quota %d: %v", memory, err)
		}
		xmx := q.Xmx()
		xms := q.Xms()
		if xmx == xms {
			continue
		}
		// Compare the numeric values of the two heap flags.
		if atoiMB(t, xms) > atoiMB(t, xmx) {
			t.Fatalf("xms %s exceeds xmx %s", xms, xmx)
		}
	}
}

func atoiMB(t *testing.T, value string) int {
	t.Helper()
	if !strings.HasSuffix(value, "M") {
		t.Fatalf("heap flag %q is not in megabytes", value)
	}
	n := 0
	for _, r := range strings.TrimSuffix(value, "M") {
		if r < '0' || r > '9' {
			t.Fatalf("heap flag %q is not numeric", value)
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func TestQuotaEnvCarriesLimitsToNonJVMCores(t *testing.T) {
	q, err := NewQuota(512, 4)
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	env := strings.Join(q.Env(), " ")
	for _, want := range []string{"MC_DEV_SERVE_MEMORY_MB=512", "MC_DEV_SERVE_CPU_QUOTA=4", "GOMAXPROCS=4", "RAYON_NUM_THREADS=4"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %q in %v", want, env)
		}
	}
	view := q.View()
	if view.MemoryMB != 512 || view.CPUs != 4 || len(view.JVMArgs) == 0 {
		t.Fatalf("unexpected view: %+v", view)
	}
}
