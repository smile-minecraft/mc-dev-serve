// Package diagnostics turns build output and server logs into compact,
// structured findings. It recognises the Gradle, Maven and Cargo compiler
// diagnostics, Java stacktraces, Rust panics and watchdog reports of the
// supported cores, compresses the noise around them and returns a ranked Top-N
// summary instead of the raw log.
package diagnostics

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Kind names one family of structured finding.
type Kind string

const (
	// KindGradle is a Gradle/Kotlin compiler diagnostic.
	KindGradle Kind = "gradle-compile"
	// KindMaven is a Maven compiler diagnostic.
	KindMaven Kind = "maven-compile"
	// KindCargo is a Cargo/Rust compiler diagnostic.
	KindCargo Kind = "cargo-compile"
	// KindJava is a Java stacktrace of a server log.
	KindJava Kind = "java-stacktrace"
	// KindRust is a Rust panic of a server log.
	KindRust Kind = "rust-panic"
	// KindWatchdog is a watchdog timeout report of a server log.
	KindWatchdog Kind = "watchdog"
)

// Severity ranks a finding.
type Severity string

const (
	// SeverityError is a failure that stops or breaks the build or the server.
	SeverityError Severity = "error"
	// SeverityWarning is a finding that does not stop the build or the server.
	SeverityWarning Severity = "warning"
)

// Frame is one stack frame of a stacktrace, a thread dump or a panic.
type Frame struct {
	Class  string `json:"class,omitempty"`
	Method string `json:"method,omitempty"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
}

// Diagnostic is one structured finding.
type Diagnostic struct {
	Kind     Kind     `json:"kind"`
	Severity Severity `json:"severity"`
	Summary  string   `json:"summary"`
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
	Column   int      `json:"column,omitempty"`
	Frames   []Frame  `json:"frames,omitempty"`
	// Count is how often the same finding repeated in the input.
	Count int `json:"count"`
	// FirstLine is the 1-based line of the input where it was first seen.
	FirstLine int `json:"firstLine,omitempty"`
}

// Options tunes one parse run.
type Options struct {
	// TopN caps how many diagnostics are returned; zero selects DefaultTopN.
	TopN int
	// MaxFrames caps the frames kept per stacktrace; zero selects
	// DefaultMaxFrames.
	MaxFrames int
}

// Defaults of the parser.
const (
	// DefaultTopN is the number of diagnostics a summary carries by default.
	DefaultTopN = 10
	// DefaultMaxFrames is the number of frames kept per stacktrace.
	DefaultMaxFrames = 6
	// maxSummaryRunes keeps one summary short enough for a model context.
	maxSummaryRunes = 240
)

// withDefaults fills the unset options.
func (o Options) withDefaults() Options {
	if o.TopN <= 0 {
		o.TopN = DefaultTopN
	}
	if o.MaxFrames <= 0 {
		o.MaxFrames = DefaultMaxFrames
	}
	return o
}

// Summary is the compact result of one parse run. It never carries the raw
// input, so it stays small no matter how large the log was.
type Summary struct {
	Diagnostics      []Diagnostic   `json:"diagnostics"`
	TotalDiagnostics int            `json:"totalDiagnostics"`
	TotalLines       int            `json:"totalLines"`
	NoiseLines       int            `json:"noiseLines"`
	Counts           map[string]int `json:"counts,omitempty"`
	Truncated        bool           `json:"truncated"`
}

// candidate is one finding plus the position it was first seen at.
type candidate struct {
	diag      Diagnostic
	firstLine int
}

// Parse extracts the structured diagnostics of build output or a server log.
func Parse(text string, opts Options) Summary {
	opts = opts.withDefaults()
	lines := splitLines(text)
	contents := make([]string, len(lines))
	for i, line := range lines {
		contents[i] = stripLogPrefix(line)
	}

	found := make([]candidate, 0, 8)
	consumed := make([]bool, len(lines))

	for i := 0; i < len(lines); i++ {
		if consumed[i] || strings.TrimSpace(lines[i]) == "" {
			continue
		}
		matchers := []matcher{
			matchMaven, matchGradle, matchCargo,
			matchWatchdog, matchRustPanic, matchJava,
		}
		for _, match := range matchers {
			diag, next, ok := match(lines, contents, i, opts)
			if !ok {
				continue
			}
			found = append(found, candidate{diag: diag, firstLine: i + 1})
			if next <= i {
				next = i + 1
			}
			for j := i; j < next && j < len(consumed); j++ {
				consumed[j] = true
			}
			i = next - 1
			break
		}
	}

	noise := 0
	for i, line := range lines {
		if !consumed[i] && strings.TrimSpace(line) != "" {
			noise++
		}
	}

	ranked := dedupe(found)
	counts := make(map[string]int, len(ranked))
	for _, item := range ranked {
		counts[string(item.diag.Kind)] += item.diag.Count
	}

	summary := Summary{
		TotalDiagnostics: len(ranked),
		TotalLines:       len(lines),
		NoiseLines:       noise,
		Counts:           counts,
	}
	if len(ranked) > opts.TopN {
		summary.Truncated = true
		ranked = ranked[:opts.TopN]
	}
	summary.Diagnostics = make([]Diagnostic, 0, len(ranked))
	for _, item := range ranked {
		summary.Diagnostics = append(summary.Diagnostics, item.diag)
	}
	return summary
}

// matcher inspects the line at i and returns the finding it starts, plus the
// index of the first line after it.
type matcher func(raws, contents []string, i int, opts Options) (Diagnostic, int, bool)

// dedupe merges repeated findings, counts them and ranks them by severity and
// first appearance.
func dedupe(found []candidate) []candidate {
	seen := make(map[string]int, len(found))
	merged := make([]candidate, 0, len(found))
	for _, item := range found {
		item.diag.Summary = collapseSpace(item.diag.Summary)
		key := signature(item.diag)
		if at, ok := seen[key]; ok {
			merged[at].diag.Count++
			continue
		}
		if item.diag.Count == 0 {
			item.diag.Count = 1
		}
		item.diag.FirstLine = item.firstLine
		seen[key] = len(merged)
		merged = append(merged, item)
	}
	sort.SliceStable(merged, func(a, b int) bool {
		ra, rb := severityRank(merged[a].diag.Severity), severityRank(merged[b].diag.Severity)
		if ra != rb {
			return ra < rb
		}
		return merged[a].firstLine < merged[b].firstLine
	})
	return merged
}

// signature is the identity of a finding: two findings with the same signature
// are the same problem seen twice.
func signature(d Diagnostic) string {
	return fmt.Sprintf("%s|%s|%s|%d|%s", d.Kind, d.Severity, d.File, d.Line, d.Summary)
}

// severityRank orders errors before warnings.
func severityRank(s Severity) int {
	if s == SeverityWarning {
		return 1
	}
	return 0
}

// splitLines splits text into lines and drops a trailing empty line.
func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// logPrefixRE matches the "[12:34:56] [Server thread/INFO]: " prefix every
// server log line carries.
var logPrefixRE = regexp.MustCompile(`^(?:\[[^\]]*\]\s*)+:?\s*`)

// mavenMarkerRE matches the severity markers Maven prints; they carry the
// diagnostic itself, so such a line must keep its marker.
var mavenMarkerRE = regexp.MustCompile(`^\[(ERROR|WARNING)\]`)

// timestampPrefixRE matches a bare leading timestamp, as tracing and many log
// shippers print it.
var timestampPrefixRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\s+`)

// stripLogPrefix removes the timestamp and logger prefix of a server log line
// so the diagnostic itself starts the line.
func stripLogPrefix(line string) string {
	trimmed := strings.TrimLeft(line, " \t")
	if mavenMarkerRE.MatchString(trimmed) {
		return line
	}
	out := timestampPrefixRE.ReplaceAllString(trimmed, "")
	if strings.HasPrefix(out, "[") {
		out = logPrefixRE.ReplaceAllString(out, "")
	}
	out = strings.TrimLeft(out, " \t")
	if strings.TrimSpace(out) == "" {
		return line
	}
	return out
}

// collapseSpace collapses runs of whitespace and shortens an over-long text.
func collapseSpace(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if runes := []rune(s); len(runes) > maxSummaryRunes {
		s = string(runes[:maxSummaryRunes]) + "..."
	}
	return s
}

// summarize renders "<class>: <message>" the way a reader expects it.
func summarize(class, message string) string {
	message = collapseSpace(message)
	if message == "" {
		return class
	}
	return collapseSpace(class + ": " + message)
}
