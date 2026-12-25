package instance

import (
	"fmt"
	"strconv"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
)

// Quota bounds.
const (
	// DefaultMemoryMB is the heap limit of an instance that does not ask for
	// one. A quota is always concrete: an instance never runs unbounded.
	DefaultMemoryMB = 1024
	// MinMemoryMB is the smallest heap the daemon accepts.
	MinMemoryMB = 128
	// MaxMemoryMB is the largest heap the daemon accepts.
	MaxMemoryMB = 65536
	// DefaultCPUs is the processor budget of an instance that does not ask for
	// one.
	DefaultCPUs = 2
	// MinCPUs is the smallest processor budget.
	MinCPUs = 1
	// MaxCPUs is the largest processor budget.
	MaxCPUs = 64

	minHeapMB = 32
)

// Quota is a validated per-instance resource budget.
type Quota struct {
	// MemoryMB is the maximum heap (-Xmx) of the instance.
	MemoryMB int
	// CPUs is the number of processors the instance may use.
	CPUs int
}

// NewQuota validates a requested budget and fills unset fields with the
// defaults. A zero value selects the default, a negative or out-of-range value
// is rejected instead of silently running unbounded.
func NewQuota(memoryMB, cpus int) (Quota, error) {
	if memoryMB < 0 {
		return Quota{}, fmt.Errorf("instance: memory quota %d must not be negative", memoryMB)
	}
	if memoryMB == 0 {
		memoryMB = DefaultMemoryMB
	}
	if memoryMB < MinMemoryMB || memoryMB > MaxMemoryMB {
		return Quota{}, fmt.Errorf("instance: memory quota %d is outside %d-%d MB", memoryMB, MinMemoryMB, MaxMemoryMB)
	}
	if cpus < 0 {
		return Quota{}, fmt.Errorf("instance: cpu quota %d must not be negative", cpus)
	}
	if cpus == 0 {
		cpus = DefaultCPUs
	}
	if cpus < MinCPUs || cpus > MaxCPUs {
		return Quota{}, fmt.Errorf("instance: cpu quota %d is outside %d-%d", cpus, MinCPUs, MaxCPUs)
	}
	return Quota{MemoryMB: memoryMB, CPUs: cpus}, nil
}

// Xmx returns the maximum heap flag value, for example "1024M".
func (q Quota) Xmx() string { return strconv.Itoa(q.MemoryMB) + "M" }

// Xms returns the initial heap flag value. It is half of the maximum heap and
// never exceeds it.
func (q Quota) Xms() string {
	initial := q.MemoryMB / 2
	if initial < minHeapMB {
		initial = minHeapMB
	}
	if initial > q.MemoryMB {
		initial = q.MemoryMB
	}
	return strconv.Itoa(initial) + "M"
}

// JVMArgs returns the flags that enforce this quota on a JVM core.
func (q Quota) JVMArgs() []string {
	return []string{
		"-Xms" + q.Xms(),
		"-Xmx" + q.Xmx(),
		"-XX:ActiveProcessorCount=" + strconv.Itoa(q.CPUs),
		"-XX:+ExitOnOutOfMemoryError",
	}
}

// Env returns the environment overrides that carry this quota to a non-JVM
// core, which has no JVM flags to read.
func (q Quota) Env() []string {
	cpus := strconv.Itoa(q.CPUs)
	return []string{
		"MC_DEV_SERVE_MEMORY_MB=" + strconv.Itoa(q.MemoryMB),
		"MC_DEV_SERVE_CPU_QUOTA=" + cpus,
		"GOMAXPROCS=" + cpus,
		"RAYON_NUM_THREADS=" + cpus,
	}
}

// View renders the quota for the daemon protocol.
func (q Quota) View() api.ResourceQuota {
	return api.ResourceQuota{
		MemoryMB: q.MemoryMB,
		CPUs:     q.CPUs,
		JVMArgs:  q.JVMArgs(),
		Env:      q.Env(),
	}
}
