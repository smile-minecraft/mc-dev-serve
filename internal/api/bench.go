package api

// Bench routes. The exclusive benchmark lock makes the difference between a
// benchmark that measures one instance alone and a number that is polluted by
// another instance competing for the same CPU and RAM.
const (
	// BenchLockPath acquires (POST) and releases (DELETE) the benchmark lock.
	BenchLockPath = "/api/v1/bench/lock"
)

// BenchLockRequest asks the daemon for the exclusive benchmark lock. The
// default (AllowShared false) refuses to run while any other instance of the
// container still runs, because a shared container never yields a valid MSPT
// baseline.
type BenchLockRequest struct {
	// Instance is the instance the benchmark drives.
	Instance string `json:"instance"`
	// AllowShared keeps the lock non-exclusive: the benchmark may run next to
	// other instances, but it is explicitly reported as not benchmark valid.
	AllowShared bool `json:"allowShared,omitempty"`
}

// BenchLockResponse is the state of the benchmark lock once it was taken.
type BenchLockResponse struct {
	// Token authorizes the matching DELETE that releases the lock.
	Token string `json:"token"`
	// Instance is the instance the lock was granted to.
	Instance string `json:"instance"`
	// Exclusive is true only when no other instance was active.
	Exclusive bool `json:"exclusive"`
	// BenchmarkValid is true only when the run may be read as a baseline.
	BenchmarkValid bool `json:"benchmarkValid"`
	// ActiveInstances lists the other instances that were running or starting
	// when the lock was taken.
	ActiveInstances []string `json:"activeInstances"`
	// Warning explains why the run is not a valid baseline, if it is not.
	Warning string `json:"warning,omitempty"`
}
