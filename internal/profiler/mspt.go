package profiler

import (
	"encoding/json"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// MSPTStats is the tick duration summary of one benchmark run. Every value is
// a millisecond duration of one server tick, so a healthy server stays well
// below the 50ms tick budget.
type MSPTStats struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
	Avg float64 `json:"avg"`
	// Samples is how many tick durations the summary is based on.
	Samples int `json:"samples"`
}

var (
	// msptKeyValue matches the explicit key/value pairs Spark and the JVM
	// profilers print, for example "P99: 41.2 ms" or "median=9.8".
	msptKeyValue = regexp.MustCompile(`(?i)\b(p50|p95|p99|median|med|95%ile|99%ile|max|maximum|avg|average|mean|mspt|samples)\b\s*[:=]?\s*([0-9]+(?:\.[0-9]+)?)`)
	// msptTickDurations matches the min/med/95%ile/max line of "spark tps".
	msptTickDurations = regexp.MustCompile(`(?i)(?:tick durations|mspt)[^\n]*\n[^\n]*?([0-9]+(?:\.[0-9]+)?)\s*/\s*([0-9]+(?:\.[0-9]+)?)\s*/\s*([0-9]+(?:\.[0-9]+)?)\s*/\s*([0-9]+(?:\.[0-9]+)?)`)
)

// ComputeMSPT returns the exact percentiles of one series of tick durations.
// The percentiles use the nearest-rank definition, so every reported value is
// a duration the run really measured instead of an interpolated guess.
func ComputeMSPT(samples []float64) MSPTStats {
	values := make([]float64, 0, len(samples))
	for _, sample := range samples {
		if math.IsNaN(sample) || math.IsInf(sample, 0) || sample < 0 {
			continue
		}
		values = append(values, sample)
	}
	if len(values) == 0 {
		return MSPTStats{}
	}
	sort.Float64s(values)
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return MSPTStats{
		P50:     percentile(values, 50),
		P95:     percentile(values, 95),
		P99:     percentile(values, 99),
		Max:     round2(values[len(values)-1]),
		Avg:     round2(sum / float64(len(values))),
		Samples: len(values),
	}
}

// percentile returns the nearest-rank percentile of one sorted series.
func percentile(sorted []float64, rank float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	index := int(math.Ceil(rank / 100 * float64(len(sorted))))
	if index < 1 {
		index = 1
	}
	if index > len(sorted) {
		index = len(sorted)
	}
	return round2(sorted[index-1])
}

// ParseSparkMSPT extracts the tick duration summary of a Spark tickmonitor,
// healthreport or tps output. Both the JSON and the plain text report of Spark
// are understood. It reports false when the input carried no tick duration.
func ParseSparkMSPT(text string) (MSPTStats, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return MSPTStats{}, false
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if stats, ok := parseMSPTJSON(trimmed); ok {
			return stats, true
		}
	}
	return parseMSPTText(trimmed)
}

// parseMSPTJSON reads the tick duration fields of a decoded Spark report.
func parseMSPTJSON(text string) (MSPTStats, bool) {
	var document any
	if err := json.Unmarshal([]byte(text), &document); err != nil {
		return MSPTStats{}, false
	}
	stats := MSPTStats{}
	found := false
	visitJSONPairs(document, func(key string, value any) {
		number, ok := numberValue(value)
		if !ok {
			return
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "p50", "percentile50", "median", "med", "tickmedian":
			stats.P50, found = round2(number), true
		case "p95", "percentile95", "p95ile", "tickp95":
			stats.P95, found = round2(number), true
		case "p99", "percentile99", "p99ile", "tickp99":
			stats.P99, found = round2(number), true
		case "max", "maximum", "maxmspt", "tickmax":
			stats.Max, found = round2(number), true
		case "avg", "average", "mean", "mspt", "avgtick":
			stats.Avg, found = round2(number), true
		case "samples", "samplecount", "samplescount", "ticks":
			stats.Samples, found = int(number), true
		}
	})
	if !found {
		return MSPTStats{}, false
	}
	return stats, true
}

// parseMSPTText reads the tick duration of a plain text Spark report. Fields
// the report does not state stay zero instead of being guessed.
func parseMSPTText(text string) (MSPTStats, bool) {
	stats := MSPTStats{}
	found := false
	if match := msptTickDurations.FindStringSubmatch(text); match != nil {
		median, _ := strconv.ParseFloat(match[2], 64)
		p95, _ := strconv.ParseFloat(match[3], 64)
		maximum, _ := strconv.ParseFloat(match[4], 64)
		stats.P50, stats.P95, stats.Max = round2(median), round2(p95), round2(maximum)
		found = true
	}
	for _, match := range msptKeyValue.FindAllStringSubmatch(text, -1) {
		value, err := strconv.ParseFloat(match[2], 64)
		if err != nil {
			continue
		}
		switch strings.ToLower(match[1]) {
		case "p50", "median", "med":
			stats.P50, found = round2(value), true
		case "p95", "95%ile":
			stats.P95, found = round2(value), true
		case "p99", "99%ile":
			stats.P99, found = round2(value), true
		case "max", "maximum":
			stats.Max, found = round2(value), true
		case "avg", "average", "mean":
			stats.Avg, found = round2(value), true
		case "mspt":
			if stats.Avg == 0 {
				stats.Avg = round2(value)
			}
			found = true
		case "samples":
			stats.Samples, found = int(value), true
		}
	}
	if !found {
		return MSPTStats{}, false
	}
	return stats, true
}
