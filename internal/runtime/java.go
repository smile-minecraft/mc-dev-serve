package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Supported Java major version range.
const (
	MinMajor = 8
	MaxMajor = 99

	// defaultJavaMajor is used when a Minecraft version cannot be mapped.
	defaultJavaMajor = 21
)

var javaVersionPattern = regexp.MustCompile(`version "([^"]+)"`)

// MajorForMinecraftVersion returns the Java major version a Minecraft version
// needs. The mapping follows the versions Mojang ships:
//
//	<= 1.16.5  Java 8
//	1.17       Java 16
//	1.18-1.20.4 Java 17
//	>= 1.20.5  Java 21
func MajorForMinecraftVersion(mcVersion string) int {
	parts := leadingNumbers(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(mcVersion)), "v"))
	if len(parts) < 2 || parts[0] != 1 {
		return defaultJavaMajor
	}
	minor := parts[1]
	patch := 0
	if len(parts) > 2 {
		patch = parts[2]
	}
	switch {
	case minor >= 21:
		return 21
	case minor == 20:
		if patch >= 5 {
			return 21
		}
		return 17
	case minor >= 18:
		return 17
	case minor == 17:
		return 16
	default:
		return 8
	}
}

// ResolveMajor applies an explicit override to the Minecraft version mapping.
func ResolveMajor(mcVersion string, override int) int {
	if override > 0 {
		return override
	}
	return MajorForMinecraftVersion(mcVersion)
}

// leadingNumbers extracts the numeric runs of a string, so "1.21.4" becomes
// [1 21 4] and "1.8.0_392" becomes [1 8 0 392].
func leadingNumbers(value string) []int {
	fields := strings.FieldsFunc(value, func(r rune) bool { return r < '0' || r > '9' })
	out := make([]int, 0, len(fields))
	for _, field := range fields {
		number, err := strconv.Atoi(field)
		if err != nil {
			continue
		}
		out = append(out, number)
	}
	return out
}

// DetectSystemJava looks for a Java runtime already installed in the container,
// checking JAVA_HOME and then PATH. It returns the first runtime that satisfies
// required; when none does, it returns the highest version it found so callers
// can report why the system JRE was rejected.
func DetectSystemJava(required int) (string, int, bool) {
	candidates := make([]string, 0, 2)
	seen := make(map[string]bool, 2)
	add := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		candidates = append(candidates, path)
	}
	if home := strings.TrimSpace(os.Getenv("JAVA_HOME")); home != "" {
		add(filepath.Join(home, "bin", "java"))
	}
	if found, err := exec.LookPath("java"); err == nil {
		add(found)
	}

	bestPath := ""
	bestMajor := 0
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		major, ok := javaMajorVersion(candidate)
		if !ok {
			continue
		}
		if major >= required {
			return candidate, major, true
		}
		if bestMajor == 0 || major > bestMajor {
			bestPath, bestMajor = candidate, major
		}
	}
	if bestMajor > 0 {
		return bestPath, bestMajor, true
	}
	return "", 0, false
}

// javaMajorVersion runs "<java> -version" and parses the reported major version.
func javaMajorVersion(javaPath string) (int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, javaPath, "-version").CombinedOutput()
	if len(output) == 0 {
		if err != nil {
			return 0, false
		}
		return 0, false
	}
	match := javaVersionPattern.FindSubmatch(output)
	if match == nil {
		return 0, false
	}
	return parseJavaVersion(string(match[1]))
}

// parseJavaVersion maps "1.8.0_392" to 8 and "21.0.5" to 21.
func parseJavaVersion(version string) (int, bool) {
	parts := leadingNumbers(version)
	if len(parts) == 0 {
		return 0, false
	}
	if parts[0] == 1 && len(parts) > 1 {
		return parts[1], true
	}
	return parts[0], true
}
