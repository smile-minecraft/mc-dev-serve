package profiler

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Hotspot sources. A hotspot carries the profiler that produced it, so a
// reader always knows whether the number came from Spark or from a JVM JFR
// recording.
const (
	SourceSpark = "spark"
	SourceJFR   = "jfr"
)

// Hotspot is one hot method of a profiling report. SelfPercent is the share of
// samples that were executing the method itself, TotalPercent the share that
// was inside it including its callees.
type Hotspot struct {
	Method       string  `json:"method"`
	SelfPercent  float64 `json:"selfPercent"`
	TotalPercent float64 `json:"totalPercent"`
	Samples      int     `json:"samples"`
	Source       string  `json:"source"`
}

var (
	// hotspotPercent matches one percentage of a flame tree summary line.
	hotspotPercent = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*%`)
	// hotspotSamples matches the "(1234 samples)" suffix of such a line.
	hotspotSamples = regexp.MustCompile(`(?i)\(?\s*([0-9]+)\s*samples?\s*\)?`)
	// jfrSampleHeader matches the header of one JFR execution sample.
	jfrSampleHeader = regexp.MustCompile(`(?i)^(?:jdk\.)?(?:execution.?sample|native.?method.?sample)\b.*\{?\s*$`)
	// jfrFrame matches one stack frame of a JFR recording.
	jfrFrame = regexp.MustCompile(`^\s+([A-Za-z0-9_$.<>]+)\(`)
	// jfrSummaryRow matches one row of a "jfr summary" table.
	jfrSummaryRow = regexp.MustCompile(`^(\S+)\s+([0-9][0-9,]*)\b`)
)

// ParseSparkHotspots returns the hottest methods of a Spark profiler report,
// either the JSON document or the flame tree summary text Spark prints. The
// result is sorted by self time and truncated to the Top-N.
func ParseSparkHotspots(text string, topN int) []Hotspot {
	limit := normalizeTopN(topN)
	if hotspots, ok := parseHotspotJSON(text, SourceSpark); ok {
		return capHotspots(hotspots, limit)
	}
	return capHotspots(parseHotspotText(text, SourceSpark), limit)
}

// ParseJFRHotspots returns the hottest methods of a JVM Flight Recorder
// recording. It understands the "jfr print" text of jdk.ExecutionSample
// events, the JSON sample documents of "jfr print --json" and, as a fallback,
// the plain text percentage lines of "jfr view" or the event counts of
// "jfr summary". The result is sorted by self time and truncated to the Top-N.
func ParseJFRHotspots(text string, topN int) []Hotspot {
	limit := normalizeTopN(topN)
	if hotspots, ok := parseHotspotJSON(text, SourceJFR); ok {
		return capHotspots(hotspots, limit)
	}
	if hotspots := parseJFRBlocks(text); len(hotspots) > 0 {
		return capHotspots(hotspots, limit)
	}
	if hotspots := parseHotspotText(text, SourceJFR); len(hotspots) > 0 {
		return capHotspots(hotspots, limit)
	}
	return capHotspots(parseJFRSummary(text), limit)
}

// parseHotspotJSON reads the hotspot objects of a decoded profiler document.
func parseHotspotJSON(text string, source string) ([]Hotspot, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	var document any
	if err := json.Unmarshal([]byte(trimmed), &document); err != nil {
		return nil, false
	}
	hotspots := []Hotspot{}
	visitJSON(document, func(current any) {
		object, ok := current.(map[string]any)
		if !ok {
			return
		}
		if hotspot, okHotspot := hotspotOf(object, source); okHotspot {
			hotspots = append(hotspots, hotspot)
		}
	})
	if len(hotspots) == 0 {
		return nil, false
	}
	return hotspots, true
}

// hotspotOf projects one decoded JSON object onto a hotspot. It reports false
// when the object carries neither a method name nor a percentage.
func hotspotOf(object map[string]any, source string) (Hotspot, bool) {
	keys := lowerKeys(object)
	name := lookupString(object, "method", "name", "signature", "frame", "label")
	class := lookupString(object, "class", "className", "classname", "type")
	if name == "" {
		return Hotspot{}, false
	}
	if class != "" && !strings.Contains(name, ".") && !strings.Contains(name, "::") {
		name = class + "." + name
	}
	self, hasSelf := lookupNumber(keys, "selfpercent", "selfpct", "selfpercentage", "self", "percent", "percentage")
	total, hasTotal := lookupNumber(keys, "totalpercent", "totalpct", "totalpercentage", "total", "cumulative", "cumulativepercent")
	samples, _ := lookupNumber(keys, "samples", "samplecount", "hits", "count")
	if !hasSelf && !hasTotal && samples == 0 {
		return Hotspot{}, false
	}
	if !hasTotal {
		total = self
	}
	return Hotspot{
		Method:       name,
		SelfPercent:  round2(self),
		TotalPercent: round2(total),
		Samples:      int(samples),
		Source:       source,
	}, true
}

// parseHotspotText reads the flame tree summary lines of a text report, for
// example "net.minecraft.server.MinecraftServer.tick 23.45% 40.12% (1234
// samples)". A line with one percentage states self and total time at once.
func parseHotspotText(text string, source string) []Hotspot {
	hotspots := []Hotspot{}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		matches := hotspotPercent.FindAllStringSubmatchIndex(trimmed, -1)
		if len(matches) == 0 {
			continue
		}
		name := methodName(trimmed[:matches[0][0]])
		if name == "" {
			continue
		}
		self := parseFloat(trimmed[matches[0][2]:matches[0][3]])
		total := self
		if len(matches) > 1 {
			total = parseFloat(trimmed[matches[1][2]:matches[1][3]])
		}
		samples := 0
		if sample := hotspotSamples.FindStringSubmatch(trimmed); sample != nil {
			samples, _ = strconv.Atoi(sample[1])
		}
		hotspots = append(hotspots, Hotspot{
			Method:       name,
			SelfPercent:  round2(self),
			TotalPercent: round2(total),
			Samples:      samples,
			Source:       source,
		})
	}
	return hotspots
}

// methodName extracts the qualified method name that precedes the percentages
// of one summary line. It returns an empty string when the prefix does not
// look like a method, so header and noise lines are skipped.
func methodName(prefix string) string {
	fields := strings.Fields(prefix)
	for i := len(fields) - 1; i >= 0; i-- {
		token := cleanMethodToken(fields[i])
		if token == "" {
			continue
		}
		if !strings.ContainsAny(token, "./$") || len(token) < 3 {
			return ""
		}
		return token
	}
	return ""
}

// cleanMethodToken strips the decorations a summary line adds around a method
// name, for example a leading dash, a trailing colon or a frame location.
func cleanMethodToken(token string) string {
	trimmed := strings.TrimLeft(token, "-*+|>\"'`")
	if cut := strings.IndexAny(trimmed, "(<[{,"); cut >= 0 {
		trimmed = trimmed[:cut]
	}
	trimmed = strings.TrimRight(trimmed, ":;,")
	return trimmed
}

// parseJFRBlocks counts the frames of every jdk.ExecutionSample event of a
// "jfr print" recording. The first frame of a sample is the method that was
// running, every frame of the sample counts towards its total time.
func parseJFRBlocks(text string) []Hotspot {
	samples := 0
	selfCounts := map[string]int{}
	totalCounts := map[string]int{}
	inBlock, inStack := false, false
	var frames []string
	finish := func() {
		if len(frames) > 0 {
			samples++
			selfCounts[frames[0]]++
			for _, frame := range frames {
				totalCounts[frame]++
			}
		}
		frames, inBlock, inStack = nil, false, false
	}
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inBlock {
			if strings.HasSuffix(trimmed, "{") && jfrSampleHeader.MatchString(trimmed) {
				inBlock, inStack = true, false
			}
			continue
		}
		switch {
		case trimmed == "}":
			finish()
		case strings.Contains(trimmed, "stackTrace"):
			inStack = true
		case strings.HasPrefix(trimmed, "]") || strings.HasPrefix(trimmed, "}"):
			inStack = false
		case inStack:
			if frame := jfrFrame.FindStringSubmatch(line); frame != nil {
				frames = append(frames, frame[1])
			}
		}
	}
	finish()
	if samples == 0 {
		return nil
	}
	hotspots := make([]Hotspot, 0, len(selfCounts))
	for method, count := range selfCounts {
		hotspots = append(hotspots, Hotspot{
			Method:       method,
			SelfPercent:  round2(float64(count) / float64(samples) * 100),
			TotalPercent: round2(float64(totalCounts[method]) / float64(samples) * 100),
			Samples:      count,
			Source:       SourceJFR,
		})
	}
	return hotspots
}

// parseJFRSummary reads the event counts of a "jfr summary" table. It ranks
// the events by sample count, which is the only signal such a summary carries.
func parseJFRSummary(text string) []Hotspot {
	type row struct {
		name  string
		count int
	}
	rows := []row{}
	total := 0
	for _, line := range strings.Split(text, "\n") {
		match := jfrSummaryRow.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil || !strings.Contains(match[1], ".") {
			continue
		}
		count, err := strconv.Atoi(strings.ReplaceAll(match[2], ",", ""))
		if err != nil || count <= 0 {
			continue
		}
		rows = append(rows, row{name: match[1], count: count})
		total += count
	}
	if total == 0 {
		return nil
	}
	hotspots := make([]Hotspot, 0, len(rows))
	for _, current := range rows {
		percent := round2(float64(current.count) / float64(total) * 100)
		hotspots = append(hotspots, Hotspot{
			Method:       current.name,
			SelfPercent:  percent,
			TotalPercent: percent,
			Samples:      current.count,
			Source:       SourceJFR,
		})
	}
	return hotspots
}

// parseFloat parses one duration or percentage of a report line.
func parseFloat(raw string) float64 {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return 0
	}
	return value
}
