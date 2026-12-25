package diagnostics

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	// rustPanicLegacyRE matches the pre-1.73 panic line:
	// "thread 'main' panicked at 'index out of bounds', src/main.rs:42:5".
	rustPanicLegacyRE = regexp.MustCompile(`^thread '([^']*)' panicked at '(.*)', (.+?):(\d+):(\d+)\s*$`)
	// rustPanicRE matches the current panic line:
	// "thread 'main' panicked at src/main.rs:42:5:".
	rustPanicRE = regexp.MustCompile(`^thread '([^']*)' panicked at (.+?):(\d+):(\d+):?\s*$`)
	// javaThreadRE matches 'Exception in thread "main" java.lang.Foo: message'.
	javaThreadRE = regexp.MustCompile(`^Exception in thread "[^"]*" ([A-Za-z_$][\w$.]*(?:Exception|Error|Throwable))(?::\s*(.*))?$`)
	// javaCauseRE matches 'Caused by: java.lang.Foo: message'.
	javaCauseRE = regexp.MustCompile(`^Caused by:\s*([A-Za-z_$][\w$.]*(?:Exception|Error|Throwable))(?::\s*(.*))?$`)
	// javaBareRE matches a qualified exception class at the start of a
	// stacktrace, for example 'java.lang.NullPointerException: null'.
	javaBareRE = regexp.MustCompile(`^([A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)+)(?::\s*(.*))?$`)
	// javaFrameRE matches one stack frame:
	// "at net.minecraft.server.MinecraftServer.tickServer(MinecraftServer.java:1234)".
	javaFrameRE = regexp.MustCompile(`^\s*at\s+([\w$./]+)\.([\w$<>]+)\(([^)]*)\)`)
	// javaMoreRE matches the elided frames marker: "... 12 more".
	javaMoreRE = regexp.MustCompile(`^\s*\.\.\.\s+\d+\s+more\s*$`)
	// javaLocRE matches the "File.java:42" part of a frame location.
	javaLocRE = regexp.MustCompile(`^(.+?):(\d+)$`)
	// watchdogTickRE matches the tick overrun a watchdog reports.
	watchdogTickRE = regexp.MustCompile(`A single server tick took\s+([\d.]+)\s+seconds`)
	// watchdogDumpRE matches the header of a thread dump.
	watchdogDumpRE = regexp.MustCompile(`(?i)(server )?thread dump`)
	// watchdogStallRE matches a watchdog line that reports a stall.
	watchdogStallRE = regexp.MustCompile(`(?i)watchdog.*(timeout|timed out|stall|stuck|took|exceed|crash)`)
	// watchdogFollowRE matches the lines that belong to a watchdog report
	// before its thread dump starts.
	watchdogFollowRE = regexp.MustCompile(`(?i)^(considering it to be crashed|server thread dump|thread dump|looking for the stuck thread)`)
	// threadHeaderRE matches a thread dump header such as
	// '"Server thread" #12 prio=5 os_prio=0'.
	threadHeaderRE = regexp.MustCompile(`^"[^"]+"\s+#?\d*\s*(prio=|daemon|tid=)`)
	// tickCounterRE matches the tick and task lines of a thread dump.
	tickCounterRE = regexp.MustCompile(`(?i)^(tick\s*#?\d+|running task[: ].*)$`)
)

// watchdogScanLines bounds how far a watchdog report is scanned for the stuck
// frames.
const watchdogScanLines = 80

// matchJava reads a Java stacktrace header and its frames, dropping the frames
// of the JDK and the build tooling that surround the real cause.
func matchJava(_, contents []string, i int, opts Options) (Diagnostic, int, bool) {
	line := contents[i]
	class, message := "", ""
	switch {
	case javaThreadRE.MatchString(line):
		m := javaThreadRE.FindStringSubmatch(line)
		class, message = m[1], m[2]
	case javaCauseRE.MatchString(line):
		m := javaCauseRE.FindStringSubmatch(line)
		class, message = m[1], m[2]
	default:
		m := javaBareRE.FindStringSubmatch(line)
		if m == nil || !isThrowableName(m[1]) {
			return Diagnostic{}, i, false
		}
		class, message = m[1], m[2]
	}

	frames, next := collectFrames(contents, i+1, opts.MaxFrames)
	diag := Diagnostic{
		Kind:     KindJava,
		Severity: SeverityError,
		Summary:  summarize(class, message),
		Frames:   frames,
	}
	if len(frames) > 0 {
		diag.File = frames[0].File
		diag.Line = frames[0].Line
	}
	return diag, next, true
}

// isThrowableName reports whether a qualified class name ends with one of the
// throwable suffixes.
func isThrowableName(class string) bool {
	simple := class
	if dot := strings.LastIndex(simple, "."); dot >= 0 {
		simple = simple[dot+1:]
	}
	return strings.HasSuffix(simple, "Exception") ||
		strings.HasSuffix(simple, "Error") ||
		strings.HasSuffix(simple, "Throwable")
}

// collectFrames reads the frames that follow a stacktrace header and returns
// the first line after them.
func collectFrames(contents []string, start, limit int) ([]Frame, int) {
	frames := make([]Frame, 0, 4)
	kept := 0
	next := start
	for ; next < len(contents); next++ {
		line := contents[next]
		if javaMoreRE.MatchString(line) {
			continue
		}
		m := javaFrameRE.FindStringSubmatch(line)
		if m == nil {
			break
		}
		if isFrameworkFrame(m[1]) || (limit > 0 && kept >= limit) {
			continue
		}
		frames = append(frames, frameOf(m[1], m[2], m[3]))
		kept++
	}
	return frames, next
}

// frameOf builds one frame out of the three parts of a stack frame line.
func frameOf(class, method, location string) Frame {
	frame := Frame{Class: class, Method: method}
	if slash := strings.LastIndex(frame.Class, "/"); slash >= 0 {
		frame.Class = frame.Class[slash+1:]
	}
	if m := javaLocRE.FindStringSubmatch(strings.TrimSpace(location)); m != nil {
		frame.File = m[1]
		frame.Line, _ = strconv.Atoi(m[2])
	}
	return frame
}

// frameworkPrefixes lists the packages whose frames only hide the cause.
var frameworkPrefixes = []string{
	"java.", "javax.", "jdk.", "sun.", "com.sun.",
	"kotlin.", "kotlinx.", "scala.", "groovy.",
	"org.junit.", "org.gradle.", "org.opentest4j.",
}

// isFrameworkFrame reports whether a frame belongs to the platform or the test
// tooling rather than to the code under test.
func isFrameworkFrame(class string) bool {
	name := class
	if slash := strings.LastIndex(name, "/"); slash >= 0 {
		name = name[slash+1:]
	}
	for _, prefix := range frameworkPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// matchRustPanic reads a Rust panic and the message printed below it.
func matchRustPanic(_, contents []string, i int, _ Options) (Diagnostic, int, bool) {
	line := contents[i]
	if m := rustPanicLegacyRE.FindStringSubmatch(line); m != nil {
		lineNo, _ := strconv.Atoi(m[4])
		column, _ := strconv.Atoi(m[5])
		return Diagnostic{
			Kind:     KindRust,
			Severity: SeverityError,
			Summary:  panicSummary(m[1], m[2]),
			File:     m[3],
			Line:     lineNo,
			Column:   column,
		}, i + 1, true
	}
	m := rustPanicRE.FindStringSubmatch(line)
	if m == nil {
		return Diagnostic{}, i, false
	}
	lineNo, _ := strconv.Atoi(m[3])
	column, _ := strconv.Atoi(m[4])

	next := i + 1
	parts := make([]string, 0, 2)
	for ; next < len(contents) && next <= i+3; next++ {
		text := strings.TrimSpace(contents[next])
		if text == "" || strings.HasPrefix(text, "note:") || strings.HasPrefix(text, "stack backtrace:") {
			break
		}
		parts = append(parts, text)
	}
	return Diagnostic{
		Kind:     KindRust,
		Severity: SeverityError,
		Summary:  panicSummary(m[1], strings.Join(parts, " ")),
		File:     m[2],
		Line:     lineNo,
		Column:   column,
	}, next, true
}

// panicSummary renders the panic headline of one thread.
func panicSummary(thread, message string) string {
	head := "panic in thread '" + thread + "'"
	if message = collapseSpace(message); message == "" {
		return head
	}
	return collapseSpace(head + ": " + message)
}

// matchWatchdog reads a watchdog report and the stuck frames of its thread
// dump.
func matchWatchdog(_, contents []string, i int, opts Options) (Diagnostic, int, bool) {
	summary := watchdogSummary(contents[i])
	if summary == "" {
		return Diagnostic{}, i, false
	}
	diag := Diagnostic{Kind: KindWatchdog, Severity: SeverityError, Summary: summary}

	limit := i + 1 + watchdogScanLines
	if limit > len(contents) {
		limit = len(contents)
	}
	kept := 0
	next := i + 1
	for ; next < limit; next++ {
		text := contents[next]
		if isDumpNoise(text) || watchdogFollowRE.MatchString(text) {
			continue
		}
		// The report ends at the first line that is neither part of the
		// thread dump nor one of its frames.
		m := javaFrameRE.FindStringSubmatch(text)
		if m == nil {
			break
		}
		if isFrameworkFrame(m[1]) || (opts.MaxFrames > 0 && kept >= opts.MaxFrames) {
			continue
		}
		diag.Frames = append(diag.Frames, frameOf(m[1], m[2], m[3]))
		kept++
	}
	if len(diag.Frames) > 0 {
		diag.File = diag.Frames[0].File
		diag.Line = diag.Frames[0].Line
	}
	return diag, next, true
}

// isDumpNoise reports whether a thread dump line carries no frame.
func isDumpNoise(text string) bool {
	return strings.TrimSpace(text) == "" ||
		threadHeaderRE.MatchString(text) ||
		javaMoreRE.MatchString(text) ||
		tickCounterRE.MatchString(text)
}

// watchdogSummary returns the headline of a watchdog line, or an empty string
// when the line is not one.
func watchdogSummary(line string) string {
	switch {
	case watchdogTickRE.MatchString(line):
		return collapseSpace(watchdogTickRE.FindStringSubmatch(line)[0])
	case watchdogDumpRE.MatchString(line):
		return collapseSpace(line)
	case watchdogStallRE.MatchString(line):
		return collapseSpace(line)
	}
	return ""
}
