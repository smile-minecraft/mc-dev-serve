package diagnostics

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	// kotlinDiagRE matches Kotlin compiler diagnostics as Gradle prints them:
	// "e: file:///path/Foo.kt:42:13: Unresolved reference: bar".
	kotlinDiagRE = regexp.MustCompile(`^(e|w):\s+(?:file://)?(.+?):(\d+):(\d+):?\s*(.*)$`)
	// javacDiagRE matches javac diagnostics as Gradle prints them:
	// "/path/Foo.java:42: error: cannot find symbol".
	javacDiagRE = regexp.MustCompile(`^(.+\.(?:java|kt|kts|groovy|scala)):(\d+):\s*(error|warning):\s*(.*)$`)
	// mavenDiagRE matches Maven compiler diagnostics with a source location:
	// "[ERROR] /path/Bar.java:[42,13] cannot find symbol".
	mavenDiagRE = regexp.MustCompile(`^\[(ERROR|WARNING)\]\s+(.+?):\[(\d+),(\d+)\]\s*(.*)$`)
	// mavenLineRE matches Maven messages without a source location, for
	// example "[ERROR] Failed to execute goal ...".
	mavenLineRE = regexp.MustCompile(`^\[(ERROR|WARNING)\]\s+(.+)$`)
	// cargoDiagRE matches Cargo diagnostics: "error[E0308]: mismatched types".
	cargoDiagRE = regexp.MustCompile(`^(error|warning)(?:\[(E\d+)\])?:\s*(.*)$`)
	// cargoLocRE matches the source location Cargo prints below a diagnostic:
	// "  --> src/main.rs:42:13".
	cargoLocRE = regexp.MustCompile(`^\s*-->\s+(\S+?):(\d+)(?::(\d+))?\s*$`)
)

// matchMaven reads the Maven severity markers, which keep their bracket on the
// raw line.
func matchMaven(raws, _ []string, i int, _ Options) (Diagnostic, int, bool) {
	line := strings.TrimSpace(raws[i])
	if m := mavenDiagRE.FindStringSubmatch(line); m != nil {
		lineNo, _ := strconv.Atoi(m[3])
		column, _ := strconv.Atoi(m[4])
		return Diagnostic{
			Kind:     KindMaven,
			Severity: severityOf(m[1]),
			Summary:  collapseSpace(m[5]),
			File:     m[2],
			Line:     lineNo,
			Column:   column,
		}, i + 1, true
	}
	m := mavenLineRE.FindStringSubmatch(line)
	if m == nil {
		return Diagnostic{}, i, false
	}
	return Diagnostic{
		Kind:     KindMaven,
		Severity: severityOf(m[1]),
		Summary:  collapseSpace(m[2]),
	}, i + 1, true
}

// matchGradle reads the Kotlin and javac diagnostics Gradle prints.
func matchGradle(_, contents []string, i int, _ Options) (Diagnostic, int, bool) {
	line := contents[i]
	if m := kotlinDiagRE.FindStringSubmatch(line); m != nil {
		lineNo, _ := strconv.Atoi(m[3])
		column, _ := strconv.Atoi(m[4])
		summary := collapseSpace(m[5])
		if summary == "" {
			summary = "kotlin compiler " + severityWord(m[1])
		}
		return Diagnostic{
			Kind:     KindGradle,
			Severity: severityOf(m[1]),
			Summary:  summary,
			File:     m[2],
			Line:     lineNo,
			Column:   column,
		}, i + 1, true
	}
	m := javacDiagRE.FindStringSubmatch(line)
	if m == nil {
		return Diagnostic{}, i, false
	}
	lineNo, _ := strconv.Atoi(m[2])
	return Diagnostic{
		Kind:     KindGradle,
		Severity: severityOf(m[3]),
		Summary:  collapseSpace(m[4]),
		File:     m[1],
		Line:     lineNo,
	}, i + 1, true
}

// matchCargo reads a Cargo diagnostic and the source location printed below
// it.
func matchCargo(_, contents []string, i int, _ Options) (Diagnostic, int, bool) {
	line := contents[i]
	m := cargoDiagRE.FindStringSubmatch(line)
	if m == nil {
		return Diagnostic{}, i, false
	}
	summary := collapseSpace(m[3])
	if m[2] != "" {
		summary = m[2] + ": " + summary
	}
	diag := Diagnostic{
		Kind:     KindCargo,
		Severity: severityOf(m[1]),
		Summary:  summary,
	}
	next := i + 1
	// Cargo prints the source location on one of the next few lines.
	for j := i + 1; j < len(contents) && j <= i+4; j++ {
		loc := cargoLocRE.FindStringSubmatch(contents[j])
		if loc == nil {
			continue
		}
		diag.File = loc[1]
		diag.Line, _ = strconv.Atoi(loc[2])
		if loc[3] != "" {
			diag.Column, _ = strconv.Atoi(loc[3])
		}
		next = j + 1
		break
	}
	return diag, next, true
}

// severityOf maps the marker words of the compilers onto a severity.
func severityOf(marker string) Severity {
	switch strings.ToUpper(strings.TrimSpace(marker)) {
	case "W", "WARN", "WARNING":
		return SeverityWarning
	}
	return SeverityError
}

// severityWord renders the single-letter Kotlin marker as a word.
func severityWord(marker string) string {
	if severityOf(marker) == SeverityWarning {
		return "warning"
	}
	return "error"
}
