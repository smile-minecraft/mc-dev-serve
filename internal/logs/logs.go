// Package logs reads the raw log a server writes to disk and answers compact
// queries over it: a ranked Top-N diagnostic summary by default, and an
// explicit, bounded tail only when a caller asks for raw lines. The raw log
// itself stays on disk, so a large console log never reaches a model context.
package logs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/diagnostics"
)

const (
	// MaxTailLines is the hard cap of a tail request; a caller that asks for
	// more raw lines is answered with this many and a truncation flag.
	MaxTailLines = 500
)

// ErrNotFound reports a log or build output file that does not exist.
var ErrNotFound = errors.New("logs: file not found")

// Query selects what to read from one raw log.
type Query struct {
	// Path is the raw log file to read; required.
	Path string
	// Since keeps the lines newer than a point in time. It accepts an RFC3339
	// timestamp or a duration relative to now such as "5m" or "30s".
	Since string
	// TopN caps the returned diagnostics; zero selects the parser default.
	TopN int
	// TailLines returns the last N raw lines of the filtered log when it is
	// positive. It is off by default: raw lines are opt-in.
	TailLines int
	// Now overrides the clock used for relative "since" values.
	Now time.Time
}

// Result is the compact answer of one log query.
type Result struct {
	RawLogPath       string                   `json:"rawLogPath"`
	Since            string                   `json:"since,omitempty"`
	TotalLines       int                      `json:"totalLines"`
	FilteredLines    int                      `json:"filteredLines"`
	Diagnostics      []diagnostics.Diagnostic `json:"diagnostics"`
	TotalDiagnostics int                      `json:"totalDiagnostics"`
	NoiseLines       int                      `json:"noiseLines"`
	Counts           map[string]int           `json:"counts,omitempty"`
	Truncated        bool                     `json:"truncated"`
	Tail             []string                 `json:"tail,omitempty"`
	TailTruncated    bool                     `json:"tailTruncated,omitempty"`
}

// Read answers one log query. It never returns the raw log: the result is the
// structured Top-N summary plus, when requested, a bounded tail.
func Read(q Query) (Result, error) {
	if strings.TrimSpace(q.Path) == "" {
		return Result{}, errors.New("logs: log path is required")
	}
	abs, err := filepath.Abs(q.Path)
	if err != nil {
		return Result{}, fmt.Errorf("logs: resolve %q: %w", q.Path, err)
	}
	res := Result{RawLogPath: abs}

	data, err := os.ReadFile(q.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return res, ErrNotFound
		}
		return res, fmt.Errorf("logs: read %s: %w", q.Path, err)
	}

	now := q.Now
	if now.IsZero() {
		now = time.Now()
	}
	cutoff, filter, err := ParseSince(q.Since, now)
	if err != nil {
		return res, err
	}

	lines := splitLines(string(data))
	filtered := lines
	if filter {
		filtered = filterSince(lines, cutoff, fileTime(q.Path), now)
		res.Since = cutoff.Format(time.RFC3339)
	}

	summary := diagnostics.Parse(strings.Join(filtered, "\n"), diagnostics.Options{TopN: q.TopN})
	res.TotalLines = len(lines)
	res.FilteredLines = len(filtered)
	res.Diagnostics = summary.Diagnostics
	res.TotalDiagnostics = summary.TotalDiagnostics
	res.NoiseLines = summary.NoiseLines
	res.Counts = summary.Counts
	res.Truncated = summary.Truncated

	if q.TailLines > 0 {
		limit := q.TailLines
		if limit > MaxTailLines {
			limit = MaxTailLines
			res.TailTruncated = true
		}
		start := len(filtered) - limit
		if start < 0 {
			start = 0
		}
		res.Tail = append([]string(nil), filtered[start:]...)
	}
	return res, nil
}

// BuildQuery selects the build output to parse.
type BuildQuery struct {
	// Text is build output to parse directly.
	Text string
	// Path is a file that holds the build output.
	Path string
	// TopN caps the returned diagnostics.
	TopN int
}

// ParseBuild parses Gradle, Maven or Cargo build output given inline or as a
// file path.
func ParseBuild(q BuildQuery) (diagnostics.Summary, error) {
	text := q.Text
	if strings.TrimSpace(text) == "" && strings.TrimSpace(q.Path) != "" {
		data, err := os.ReadFile(q.Path)
		if err != nil {
			if os.IsNotExist(err) {
				return diagnostics.Summary{}, ErrNotFound
			}
			return diagnostics.Summary{}, fmt.Errorf("logs: read build output %s: %w", q.Path, err)
		}
		text = string(data)
	}
	if strings.TrimSpace(text) == "" {
		return diagnostics.Summary{}, errors.New("logs: build output text or path is required")
	}
	return diagnostics.Parse(text, diagnostics.Options{TopN: q.TopN}), nil
}

// ParseSince resolves a "since" filter into an absolute cutoff. It accepts an
// RFC3339 timestamp or a duration relative to now such as "5m" or "30s". An
// empty specification disables the filter.
func ParseSince(spec string, now time.Time) (time.Time, bool, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return time.Time{}, false, nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, spec); err == nil {
			return ts, true, nil
		}
	}
	d, err := time.ParseDuration(spec)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("logs: invalid since %q: expected an RFC3339 timestamp or a duration such as 5m", spec)
	}
	if d <= 0 {
		return time.Time{}, false, fmt.Errorf("logs: since duration must be positive, got %q", spec)
	}
	if now.IsZero() {
		now = time.Now()
	}
	return now.Add(-d), true, nil
}

// fileTime reports the modification time of a log, which anchors the
// time-of-day timestamps the JVM cores print.
func fileTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// filterSince keeps the lines newer than cutoff. A line without a timestamp
// inherits the timestamp of the line before it, so the frames of a stacktrace
// follow the header they belong to.
func filterSince(lines []string, cutoff, modTime, now time.Time) []string {
	out := make([]string, 0, len(lines))
	var last time.Time
	haveLast := false
	for _, line := range lines {
		ts, ok := lineTime(line, modTime, now)
		if ok {
			last, haveLast = ts, true
			if !ts.Before(cutoff) {
				out = append(out, line)
			}
			continue
		}
		if haveLast {
			if !last.Before(cutoff) {
				out = append(out, line)
			}
			continue
		}
		// The lines before the first timestamp belong to the file as a whole,
		// so they are kept only when the file itself is recent enough.
		if modTime.IsZero() || !modTime.Before(cutoff) {
			out = append(out, line)
		}
	}
	return out
}

var (
	// isoTimeRE matches an absolute timestamp anywhere in a log line.
	isoTimeRE = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)`)
	// clockTimeRE matches the "[15:04:05]" prefix the JVM cores print.
	clockTimeRE = regexp.MustCompile(`^\s*\[(\d{2}):(\d{2}):(\d{2})\]`)
)

// timeLayouts are the absolute layouts accepted in a log line.
var timeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
}

// lineTime extracts the timestamp of one log line. A time-of-day stamp is
// resolved against the date of the log file.
func lineTime(line string, modTime, now time.Time) (time.Time, bool) {
	if m := isoTimeRE.FindStringSubmatch(line); m != nil {
		stamp := strings.Replace(m[1], " ", "T", 1)
		for _, layout := range timeLayouts {
			if ts, err := time.Parse(layout, stamp); err == nil {
				return ts, true
			}
		}
	}
	m := clockTimeRE.FindStringSubmatch(line)
	if m == nil {
		return time.Time{}, false
	}
	hour, minute, second := atoi(m[1]), atoi(m[2]), atoi(m[3])
	day := now
	if !modTime.IsZero() {
		day = modTime
	}
	ts := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, second, 0, day.Location())
	if ts.After(now) {
		ts = ts.Add(-24 * time.Hour)
	}
	return ts, true
}

// atoi parses a two-digit clock field; a malformed field becomes zero.
func atoi(s string) int {
	value := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		value = value*10 + int(r-'0')
	}
	return value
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
