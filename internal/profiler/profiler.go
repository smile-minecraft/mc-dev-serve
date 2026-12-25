// Package profiler turns Spark and JVM Flight Recorder output into the compact
// performance summary the bench mode reports: MSPT percentiles, memory trend,
// the hottest methods and the Folia cross-thread violations of one instance.
//
// The package only uses the Go standard library, so the binary keeps building
// with CGO_ENABLED=0 and no third-party dependency.
package profiler

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// DefaultTopN is how many hotspots or exceptions a summary carries when the
// caller passes no explicit limit.
const DefaultTopN = 10

// round2 rounds one millisecond or megabyte value to two decimals, so the JSON
// a model reads stays compact instead of carrying float noise.
func round2(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return math.Round(value*100) / 100
}

// normalizeTopN resolves the Top-N limit of a summary. A non-positive limit
// selects DefaultTopN.
func normalizeTopN(topN int) int {
	if topN <= 0 {
		return DefaultTopN
	}
	return topN
}

// sortDescending orders hotspots by self time, then total time, then method
// name, so an equal ranking never depends on map iteration order.
func sortHotspots(hotspots []Hotspot) {
	sort.SliceStable(hotspots, func(i, j int) bool {
		left, right := hotspots[i], hotspots[j]
		switch {
		case left.SelfPercent != right.SelfPercent:
			return left.SelfPercent > right.SelfPercent
		case left.TotalPercent != right.TotalPercent:
			return left.TotalPercent > right.TotalPercent
		case left.Samples != right.Samples:
			return left.Samples > right.Samples
		default:
			return left.Method < right.Method
		}
	})
}

// capHotspots truncates one ranked list to its Top-N.
func capHotspots(hotspots []Hotspot, topN int) []Hotspot {
	sortHotspots(hotspots)
	if len(hotspots) > topN {
		return hotspots[:topN]
	}
	return hotspots
}

// visitJSON calls visit for every decoded JSON value, containers included.
func visitJSON(value any, visit func(any)) {
	visit(value)
	switch typed := value.(type) {
	case map[string]any:
		for _, nested := range typed {
			visitJSON(nested, visit)
		}
	case []any:
		for _, nested := range typed {
			visitJSON(nested, visit)
		}
	}
}

// visitJSONPairs calls visit for every key/value pair of every object of a
// decoded document.
func visitJSONPairs(value any, visit func(key string, value any)) {
	visitJSON(value, func(current any) {
		object, ok := current.(map[string]any)
		if !ok {
			return
		}
		for key, nested := range object {
			visit(key, nested)
		}
	})
}

// numberValue converts a decoded JSON number or a numeric string into a float.
func numberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		trimmed := strings.TrimSuffix(strings.TrimSpace(typed), "%")
		parsed, err := strconv.ParseFloat(strings.TrimSpace(trimmed), 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// lookupNumber returns the first numeric field of an object whose key matches
// one of the aliases. The aliases are tried in order, so the result never
// depends on map iteration order.
func lookupNumber(object map[string]any, aliases ...string) (float64, bool) {
	for _, alias := range aliases {
		if value, ok := object[alias]; ok {
			if number, okNumber := numberValue(value); okNumber {
				return number, true
			}
		}
		for key, value := range object {
			if !strings.EqualFold(key, alias) {
				continue
			}
			if number, okNumber := numberValue(value); okNumber {
				return number, true
			}
		}
	}
	return 0, false
}

// lookupString returns the first non-empty string field of an object whose key
// matches one of the aliases.
func lookupString(object map[string]any, aliases ...string) string {
	for _, alias := range aliases {
		for key, value := range object {
			if !strings.EqualFold(key, alias) {
				continue
			}
			if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

// lowerKeys normalizes the keys of one decoded JSON object so the alias
// lookups above are case-insensitive without scanning every key twice.
func lowerKeys(object map[string]any) map[string]any {
	normalized := make(map[string]any, len(object))
	for key, value := range object {
		normalized[strings.ToLower(key)] = value
	}
	return normalized
}
