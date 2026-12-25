package profiler

import "math"

// MemoryTrend summarizes the resident memory of one instance across a
// benchmark run. Every value is a megabyte reading in start, peak, end order,
// so a caller sees whether the load grew the heap or not.
type MemoryTrend struct {
	StartMB float64 `json:"startMb"`
	PeakMB  float64 `json:"peakMb"`
	EndMB   float64 `json:"endMb"`
	// DeltaMB is EndMB minus StartMB, so a positive value is growth under load.
	DeltaMB float64 `json:"deltaMb"`
	// Samples is how many readings the trend is based on.
	Samples int `json:"samples"`
}

// ComputeMemoryTrend folds one series of megabyte readings into a trend. An
// empty or entirely invalid series yields the zero trend.
func ComputeMemoryTrend(samples []float64) MemoryTrend {
	values := make([]float64, 0, len(samples))
	for _, sample := range samples {
		if math.IsNaN(sample) || math.IsInf(sample, 0) || sample < 0 {
			continue
		}
		values = append(values, sample)
	}
	if len(values) == 0 {
		return MemoryTrend{}
	}
	start, peak := values[0], values[0]
	for _, value := range values {
		if value > peak {
			peak = value
		}
	}
	end := values[len(values)-1]
	return MemoryTrend{
		StartMB: round2(start),
		PeakMB:  round2(peak),
		EndMB:   round2(end),
		DeltaMB: round2(end - start),
		Samples: len(values),
	}
}
