package profiler

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Folia exception kinds. Every Folia region-threading violation of a log falls
// into one of these four families, so a reader can tell a main-thread check
// from an asynchronous access at a glance.
const (
	FoliaKindMainThreadCheck = "main-thread-check"
	FoliaKindRegionOwnership = "region-ownership"
	FoliaKindAsyncAccess     = "async-access"
	FoliaKindRegionThread    = "region-thread"
)

// foliaMessageRunes caps the message of one exception, so a flood of long
// stack headers never fills the summary.
const foliaMessageRunes = 240

// foliaStackDepth is how many lines below the exception header the first
// source frame is searched for.
const foliaStackDepth = 24

// FoliaException is one de-duplicated Folia cross-thread violation. Count is
// how often the identical violation repeated in the log.
type FoliaException struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Thread  string `json:"thread,omitempty"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Count   int    `json:"count"`
}

var (
	// foliaPatterns maps a log line to the violation family it reports. The
	// order is the priority: the more specific family wins.
	foliaPatterns = []struct {
		kind    string
		pattern *regexp.Regexp
	}{
		{FoliaKindMainThreadCheck, regexp.MustCompile(`(?i)thread failed main thread check`)},
		{FoliaKindAsyncAccess, regexp.MustCompile(`(?i)asynchronously (?:access|accessing|call|called|invok|read|write|log)|asynchronous (?:access|call|invocation)|async access to`)},
		{FoliaKindRegionOwnership, regexp.MustCompile(`(?i)(?:unsupportedoperationexception|illegalstateexception).{0,120}(?:region ownership|owns? no region|does not own|not owned|owned by|outside of (?:its )?region|different region)`)},
		{FoliaKindRegionThread, regexp.MustCompile(`(?i)regioni[sz]ed?[ _-]?tick[ _-]?thread|not executing on the (?:region )?(?:tick|global) thread|outside of (?:a|the) tick thread`)},
	}
	// logPrefix splits "[12:00:00] [Region Scheduler Thread #0/ERROR]: text"
	// into the logger field and the message.
	logPrefix = regexp.MustCompile(`^\s*\[[^\]]*\]\s*\[([^\]]*)\]\s*:?\s*(.*)$`)
	// logFrameLocation reads the source location of a stack frame.
	logFrameLocation = regexp.MustCompile(`([A-Za-z0-9_$]+\.java):([0-9]+)`)
	// logThreadHint reads a thread name printed inside a message.
	logThreadHint = regexp.MustCompile(`(?i)(?:on|from|by) (?:the )?([A-Za-z][A-Za-z ]{0,40}?Thread(?: #[0-9]+)?)`)
)

// ExtractFoliaExceptions finds every Folia cross-thread violation of one log,
// de-duplicates identical findings with their repeat count and resolves the
// file and line of the first source frame. The result is sorted by repeat
// count; a non-positive topN returns every finding.
func ExtractFoliaExceptions(logText string, topN int) []FoliaException {
	lines := strings.Split(logText, "\n")
	records := make([]*FoliaException, 0, 4)
	index := map[string]*FoliaException{}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if isStackFrame(line) {
			continue
		}
		kind, ok := foliaKindOf(line)
		if !ok {
			continue
		}
		thread, message := foliaMessage(line)
		file, lineNumber := foliaLocation(lines, i)
		key := strings.Join([]string{kind, strings.ToLower(message), thread, file, strconv.Itoa(lineNumber)}, "|")
		if existing, seen := index[key]; seen {
			existing.Count++
			continue
		}
		record := &FoliaException{
			Kind:    kind,
			Message: message,
			Thread:  thread,
			File:    file,
			Line:    lineNumber,
			Count:   1,
		}
		index[key] = record
		records = append(records, record)
	}
	result := make([]FoliaException, 0, len(records))
	for _, record := range records {
		result = append(result, *record)
	}
	sort.SliceStable(result, func(i, j int) bool {
		left, right := result[i], result[j]
		switch {
		case left.Count != right.Count:
			return left.Count > right.Count
		case left.Kind != right.Kind:
			return left.Kind < right.Kind
		default:
			return left.Message < right.Message
		}
	})
	if topN > 0 && len(result) > topN {
		result = result[:topN]
	}
	return result
}

// foliaKindOf returns the violation family of one log line.
func foliaKindOf(line string) (string, bool) {
	for _, candidate := range foliaPatterns {
		if candidate.pattern.MatchString(line) {
			return candidate.kind, true
		}
	}
	return "", false
}

// frameText strips the log prefix and the indentation of one log line, so a
// stack frame of a game server log can be inspected like a plain frame.
func frameText(line string) string {
	trimmed := strings.TrimSpace(line)
	if match := logPrefix.FindStringSubmatch(trimmed); match != nil {
		trimmed = strings.TrimSpace(match[2])
	}
	return strings.TrimSpace(strings.TrimLeft(trimmed, " \t"))
}

// isStackFrame reports whether a line is a stack frame instead of an exception
// header, so a frame never starts a second finding.
func isStackFrame(line string) bool {
	trimmed := frameText(line)
	return strings.HasPrefix(trimmed, "at ") || strings.HasPrefix(trimmed, "... ")
}

// foliaMessage strips the log prefix of an exception line and returns the
// thread that logged it plus the clipped message.
func foliaMessage(line string) (thread, message string) {
	remainder := line
	threadField := ""
	if match := logPrefix.FindStringSubmatch(line); match != nil {
		threadField = strings.TrimSpace(match[1])
		remainder = match[2]
	}
	if threadField != "" {
		if before, _, cut := strings.Cut(threadField, "/"); cut {
			threadField = before
		}
	}
	message = clipMessage(strings.TrimSpace(remainder))
	if threadField != "" && strings.Contains(strings.ToLower(threadField), "thread") {
		thread = threadField
	} else if hint := logThreadHint.FindStringSubmatch(remainder); hint != nil {
		thread = strings.TrimSpace(hint[1])
	} else {
		thread = threadField
	}
	return thread, message
}

// clipMessage shortens one exception message to foliaMessageRunes runes.
func clipMessage(message string) string {
	runes := []rune(message)
	if len(runes) <= foliaMessageRunes {
		return message
	}
	return string(runes[:foliaMessageRunes])
}

// foliaLocation finds the first source frame below an exception header. A
// frame of the JDK is only used when no other frame was found, so the location
// points at the code that violated the region rule.
func foliaLocation(lines []string, header int) (string, int) {
	fallbackFile, fallbackLine := "", 0
	limit := header + foliaStackDepth
	if limit > len(lines) {
		limit = len(lines)
	}
	for i := header; i < limit; i++ {
		match := logFrameLocation.FindStringSubmatch(lines[i])
		if match == nil {
			continue
		}
		lineNumber, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		if isJDKFrame(lines[i]) {
			if fallbackFile == "" {
				fallbackFile, fallbackLine = match[1], lineNumber
			}
			continue
		}
		return match[1], lineNumber
	}
	return fallbackFile, fallbackLine
}

// isJDKFrame reports whether a frame belongs to the JDK instead of the server
// or a plugin.
func isJDKFrame(line string) bool {
	trimmed := frameText(line)
	for _, prefix := range []string{"at java.", "at javax.", "at jdk.", "at sun.", "at com.sun."} {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}
