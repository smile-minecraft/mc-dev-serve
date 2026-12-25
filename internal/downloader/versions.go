package downloader

import (
	"strconv"
	"strings"
)

// compareVersions orders dotted version strings numerically so "1.10" sorts
// after "1.9" and "1.21.4" sorts after "1.21".
func compareVersions(a, b string) int {
	left := splitVersion(a)
	right := splitVersion(b)
	for i := 0; i < len(left) || i < len(right); i++ {
		var x, y string
		if i < len(left) {
			x = left[i]
		}
		if i < len(right) {
			y = right[i]
		}
		xn, xErr := strconv.Atoi(x)
		yn, yErr := strconv.Atoi(y)
		switch {
		case xErr == nil && yErr == nil:
			if xn != yn {
				if xn < yn {
					return -1
				}
				return 1
			}
		case xErr == nil:
			return 1
		case yErr == nil:
			return -1
		default:
			if x != y {
				if x < y {
					return -1
				}
				return 1
			}
		}
	}
	return 0
}

func splitVersion(version string) []string {
	return strings.FieldsFunc(strings.ToLower(strings.TrimSpace(version)), func(r rune) bool {
		switch r {
		case '.', '-', '_', '+':
			return true
		default:
			return false
		}
	})
}

// latestVersionString returns the highest version in the list.
func latestVersionString(versions []string) string {
	best := ""
	for _, version := range versions {
		if best == "" || compareVersions(version, best) > 0 {
			best = version
		}
	}
	return best
}
