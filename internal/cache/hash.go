package cache

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"
)

// Checksum algorithms understood by the cache.
const (
	AlgoSHA256 = "sha256"
	AlgoSHA1   = "sha1"
	AlgoMD5    = "md5"
)

// ErrUnsupportedAlgo reports an unknown checksum algorithm.
var ErrUnsupportedAlgo = errors.New("cache: unsupported checksum algorithm")

// NormalizeAlgo maps algorithm spellings such as "SHA-256" onto their canonical
// lowercase name.
func NormalizeAlgo(algo string) string {
	a := strings.ToLower(strings.TrimSpace(algo))
	a = strings.ReplaceAll(a, "-", "")
	a = strings.ReplaceAll(a, "_", "")
	switch a {
	case "sha256":
		return AlgoSHA256
	case "sha1":
		return AlgoSHA1
	case "md5":
		return AlgoMD5
	default:
		return a
	}
}

// NewHasher returns a hash.Hash for the given algorithm.
func NewHasher(algo string) (hash.Hash, error) {
	switch NormalizeAlgo(algo) {
	case AlgoSHA256:
		return sha256.New(), nil
	case AlgoSHA1:
		return sha1.New(), nil
	case AlgoMD5:
		return md5.New(), nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedAlgo, algo)
	}
}

// HashReader consumes r and returns the lowercase hex digest.
func HashReader(r io.Reader, algo string) (string, error) {
	h, err := NewHasher(algo)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(h, r); err != nil {
		return "", fmt.Errorf("cache: hash stream: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashFile returns the lowercase hex digest of a file.
func HashFile(path, algo string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cache: open %s: %w", path, err)
	}
	defer f.Close()
	return HashReader(f, algo)
}

// VerifyChecksum compares an expected digest with an actual one, ignoring case
// and surrounding whitespace.
func VerifyChecksum(expected, actual string) bool {
	want := strings.ToLower(strings.TrimSpace(expected))
	got := strings.ToLower(strings.TrimSpace(actual))
	if want == "" || got == "" {
		return false
	}
	return want == got
}
