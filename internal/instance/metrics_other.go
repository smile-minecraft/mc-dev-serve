//go:build !linux

package instance

// ProcessMetrics reports a neutral reading on platforms without procfs. The
// daemon keeps serving: RAM and CPU stay at zero instead of failing the
// request, and the rest of the instance state is still reported.
func ProcessMetrics(pid int) (Metrics, error) {
	return Metrics{PID: pid, Source: SourceUnsupported}, nil
}
