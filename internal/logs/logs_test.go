package logs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/diagnostics"
)

func writeLog(t *testing.T, rows ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "console.log")
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	return path
}

func TestReadReturnsTopNDiagnostics(t *testing.T) {
	path := writeLog(t,
		"[12:00:00] [Server thread/INFO]: Starting server",
		"[12:00:01] [Server thread/ERROR]: java.lang.IllegalStateException: boom",
		"\tat com.example.plugin.TickHandler.run(TickHandler.java:42)",
		"[12:00:02] [Server thread/ERROR]: java.lang.NullPointerException: null",
		"\tat com.example.plugin.WorldState.get(WorldState.java:88)",
	)
	res, err := Read(Query{Path: path, TopN: 1})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if res.RawLogPath != path {
		t.Fatalf("rawLogPath = %q, want %q", res.RawLogPath, path)
	}
	if len(res.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", res.Diagnostics)
	}
	if res.TotalDiagnostics != 2 {
		t.Fatalf("totalDiagnostics = %d, want both findings counted", res.TotalDiagnostics)
	}
	if !res.Truncated {
		t.Fatal("truncated = false, want true")
	}
	if res.TotalLines != 5 || res.FilteredLines != 5 {
		t.Fatalf("lines = %d/%d", res.TotalLines, res.FilteredLines)
	}
	if len(res.Tail) != 0 {
		t.Fatalf("tail = %q, want none unless it is requested", res.Tail)
	}
	diag := res.Diagnostics[0]
	if diag.Kind != diagnostics.KindJava || diag.File != "TickHandler.java" || diag.Line != 42 {
		t.Fatalf("diagnostic = %+v", diag)
	}
	if res.Counts[string(diagnostics.KindJava)] != 2 {
		t.Fatalf("counts = %+v", res.Counts)
	}
}

func TestReadSinceDurationKeepsRecentLines(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-2 * time.Hour).Format(time.RFC3339)
	recent := now.Add(-10 * time.Second).Format(time.RFC3339)
	path := writeLog(t,
		old+" INFO old line",
		old+" java.lang.IllegalStateException: old boom",
		"\tat com.example.Old.run(Old.java:1)",
		recent+" INFO recent line",
		recent+" java.lang.NullPointerException: recent boom",
		"\tat com.example.Recent.run(Recent.java:12)",
	)
	res, err := Read(Query{Path: path, Since: "5m", Now: now})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if res.TotalLines != 6 || res.FilteredLines != 3 {
		t.Fatalf("lines = %d/%d, want the three recent lines", res.TotalLines, res.FilteredLines)
	}
	if len(res.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", res.Diagnostics)
	}
	if res.Diagnostics[0].File != "Recent.java" || res.Diagnostics[0].Line != 12 {
		t.Fatalf("diagnostic = %+v", res.Diagnostics[0])
	}
	if res.Since == "" {
		t.Fatal("since = empty, want the resolved cutoff")
	}
}

func TestReadSinceRFC3339(t *testing.T) {
	now := time.Now().UTC()
	cutoff := now.Add(-time.Minute)
	path := writeLog(t,
		cutoff.Add(-time.Minute).Format(time.RFC3339)+" java.lang.IllegalStateException: before",
		cutoff.Add(time.Second).Format(time.RFC3339)+" java.lang.IllegalStateException: after",
	)
	res, err := Read(Query{Path: path, Since: cutoff.Format(time.RFC3339), Now: now})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if res.FilteredLines != 1 {
		t.Fatalf("filteredLines = %d, want the line after the cutoff", res.FilteredLines)
	}
	if len(res.Diagnostics) != 1 || !strings.Contains(res.Diagnostics[0].Summary, "after") {
		t.Fatalf("diagnostics = %+v", res.Diagnostics)
	}
}

func TestReadClockTimestampsUseFileTime(t *testing.T) {
	path := writeLog(t,
		"[10:00:00] [Server thread/ERROR]: java.lang.IllegalStateException: older",
		"[11:59:00] [Server thread/ERROR]: java.lang.NullPointerException: newer",
	)
	base := time.Date(2024, 3, 1, 12, 0, 0, 0, time.Local)
	if err := os.Chtimes(path, base, base); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	res, err := Read(Query{Path: path, Since: "30m", Now: base})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if res.FilteredLines != 1 {
		t.Fatalf("filteredLines = %d, want only the newer line", res.FilteredLines)
	}
	if len(res.Diagnostics) != 1 || !strings.Contains(res.Diagnostics[0].Summary, "newer") {
		t.Fatalf("diagnostics = %+v", res.Diagnostics)
	}
}

func TestReadTailIsBounded(t *testing.T) {
	rows := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		rows = append(rows, "[12:00:00] [Server thread/INFO]: line")
	}
	path := writeLog(t, rows...)

	res, err := Read(Query{Path: path, TailLines: 3})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(res.Tail) != 3 {
		t.Fatalf("tail = %d lines, want 3", len(res.Tail))
	}
	if res.TailTruncated {
		t.Fatal("tailTruncated = true, want false")
	}

	res, err = Read(Query{Path: path, TailLines: MaxTailLines * 4})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(res.Tail) > MaxTailLines {
		t.Fatalf("tail = %d lines, want at most %d", len(res.Tail), MaxTailLines)
	}
	if !res.TailTruncated {
		t.Fatal("tailTruncated = false, want true")
	}
}

func TestReadMissingFile(t *testing.T) {
	_, err := Read(Query{Path: filepath.Join(t.TempDir(), "absent.log")})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read error = %v, want ErrNotFound", err)
	}
	if _, err := Read(Query{}); err == nil {
		t.Fatal("Read accepted a query without a path")
	}
	if _, _, err := ParseSince("yesterday", time.Now()); err == nil {
		t.Fatal("ParseSince accepted an invalid specification")
	}
	if _, _, err := ParseSince("-5m", time.Now()); err == nil {
		t.Fatal("ParseSince accepted a negative duration")
	}
}

func TestParseBuildFromTextAndFile(t *testing.T) {
	text := strings.Join([]string{
		"[ERROR] /work/proj/src/main/java/com/example/Bar.java:[42,13] cannot find symbol",
		"error[E0308]: mismatched types",
		" --> src/main.rs:42:13",
	}, "\n")

	summary, err := ParseBuild(BuildQuery{Text: text, TopN: 5})
	if err != nil {
		t.Fatalf("ParseBuild: %v", err)
	}
	if len(summary.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v", summary.Diagnostics)
	}

	path := filepath.Join(t.TempDir(), "build.log")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatalf("write build log: %v", err)
	}
	fromFile, err := ParseBuild(BuildQuery{Path: path, TopN: 5})
	if err != nil {
		t.Fatalf("ParseBuild: %v", err)
	}
	if len(fromFile.Diagnostics) != len(summary.Diagnostics) {
		t.Fatalf("file summary = %+v", fromFile.Diagnostics)
	}

	if _, err := ParseBuild(BuildQuery{Path: filepath.Join(t.TempDir(), "absent.log")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ParseBuild error = %v, want ErrNotFound", err)
	}
	if _, err := ParseBuild(BuildQuery{}); err == nil {
		t.Fatal("ParseBuild accepted an empty query")
	}
}
