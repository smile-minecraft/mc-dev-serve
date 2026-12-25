// Package cache manages the shared cache volume that stores downloaded game
// cores and Java runtimes so several instances can reuse one copy of each
// artifact instead of duplicating bytes on disk.
//
// Layout:
//
//	<cache>/cores/<core>/<version>/<filename>       artifact bytes
//	<cache>/cores/<core>/<version>/<filename>.meta.json  checksum + origin record
//	<cache>/runtimes/<runtime-name>/                unpacked JRE with marker.json
//
// Writes are staged in a temporary file inside the destination directory,
// verified by the caller and only then renamed into place, so a crashed or
// concurrent download can never leave a half-written cache entry behind.
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRoot is the shared cache mount point used inside the container.
	DefaultRoot = "/cache"

	coresDirName    = "cores"
	runtimesDirName = "runtimes"
	metaSuffix      = ".meta.json"

	dirPerm  = 0o755
	filePerm = 0o644

	maxComponentLen = 128
)

// ErrCacheMiss reports that no cached artifact satisfied a lookup.
var ErrCacheMiss = errors.New("cache: no matching artifact")

// Manager owns the on-disk cache layout and the in-process locks that keep
// concurrent downloads of the same key from racing each other.
type Manager struct {
	root string

	mu   sync.Mutex
	keys map[string]*keyLock
}

// New prepares the cache layout below root. An empty root selects DefaultRoot.
func New(root string) (*Manager, error) {
	if strings.TrimSpace(root) == "" {
		root = DefaultRoot
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("cache: resolve root %q: %w", root, err)
	}
	m := &Manager{root: abs, keys: make(map[string]*keyLock)}
	for _, dir := range []string{abs, m.CoresDir(), m.RuntimesDir()} {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return nil, fmt.Errorf("cache: prepare %s: %w", dir, err)
		}
	}
	return m, nil
}

// Root returns the absolute cache root.
func (m *Manager) Root() string { return m.root }

// CoresDir returns the directory that holds downloaded cores.
func (m *Manager) CoresDir() string { return filepath.Join(m.root, coresDirName) }

// RuntimesDir returns the directory that holds unpacked Java runtimes.
func (m *Manager) RuntimesDir() string { return filepath.Join(m.root, runtimesDirName) }

// CoreVersionDir returns <cache>/cores/<core>/<version> after validating both
// path components.
func (m *Manager) CoreVersionDir(core, version string) (string, error) {
	if err := checkComponent("core", core); err != nil {
		return "", err
	}
	if err := checkComponent("version", version); err != nil {
		return "", err
	}
	return filepath.Join(m.CoresDir(), core, version), nil
}

// RuntimeDir returns <cache>/runtimes/<name> after validating the name.
func (m *Manager) RuntimeDir(name string) (string, error) {
	if err := checkComponent("runtime name", name); err != nil {
		return "", err
	}
	return filepath.Join(m.RuntimesDir(), name), nil
}

// CheckComponent reports whether value is safe to use as a single path
// component inside the cache tree.
func CheckComponent(kind, value string) error { return checkComponent(kind, value) }

func checkComponent(kind, value string) error {
	if value == "" {
		return fmt.Errorf("cache: %s must not be empty", kind)
	}
	if len(value) > maxComponentLen {
		return fmt.Errorf("cache: %s %q is too long", kind, value)
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_', r == '+':
		default:
			return fmt.Errorf("cache: %s %q contains unsupported character %q", kind, value, r)
		}
	}
	if strings.Contains(value, "..") {
		return fmt.Errorf("cache: %s %q must not contain %q", kind, value, "..")
	}
	if value == "." {
		return fmt.Errorf("cache: %s must not be %q", kind, value)
	}
	return nil
}

// keyLock is a single-flight mutex for one cache key. holder is closed when the
// current holder releases the key, which wakes every waiter so exactly one of
// them can take over.
type keyLock struct {
	holder chan struct{}
}

// Do runs fn while holding the process-wide lock for key. Concurrent callers
// with the same key are serialized; waiting callers give up when ctx is done.
func (m *Manager) Do(ctx context.Context, key string, fn func() error) error {
	release, err := m.acquire(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

func (m *Manager) acquire(ctx context.Context, key string) (func(), error) {
	for {
		m.mu.Lock()
		lock, held := m.keys[key]
		if !held {
			lock = &keyLock{holder: make(chan struct{})}
			m.keys[key] = lock
			m.mu.Unlock()

			var once sync.Once
			return func() {
				once.Do(func() {
					m.mu.Lock()
					if m.keys[key] == lock {
						delete(m.keys, key)
					}
					m.mu.Unlock()
					close(lock.holder)
				})
			}, nil
		}
		wait := lock.holder
		m.mu.Unlock()

		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Metadata is the checksum and origin record stored next to a cached artifact.
type Metadata struct {
	Core    string `json:"core"`
	Version string `json:"version"`
	Build   string `json:"build,omitempty"`
	// OS and Arch are only recorded for platform-specific artifacts. They stay
	// empty for portable JVM archives so one download serves every platform.
	OS         string `json:"os,omitempty"`
	Arch       string `json:"arch,omitempty"`
	Filename   string `json:"filename"`
	URL        string `json:"url,omitempty"`
	Checksum   string `json:"checksum,omitempty"`
	HashAlgo   string `json:"hashAlgo,omitempty"`
	Size       int64  `json:"size"`
	Executable bool   `json:"executable,omitempty"`
	FetchedAt  string `json:"fetchedAt,omitempty"`
}

// MetaPath returns the metadata sidecar path for a cached file.
func MetaPath(dir, filename string) string {
	return filepath.Join(dir, filename+metaSuffix)
}

// StoreArtifact moves a staged download into its final cache location and
// writes the matching metadata record. The caller must hold the key lock.
func (m *Manager) StoreArtifact(dir string, meta Metadata, tmp *TempFile) (string, error) {
	if err := checkComponent("filename", meta.Filename); err != nil {
		_ = tmp.Discard()
		return "", err
	}
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		_ = tmp.Discard()
		return "", fmt.Errorf("cache: prepare %s: %w", dir, err)
	}
	path := filepath.Join(dir, meta.Filename)
	if err := tmp.Commit(path); err != nil {
		return "", err
	}
	if meta.Size == 0 {
		if info, err := os.Stat(path); err == nil {
			meta.Size = info.Size()
		}
	}
	if err := WriteMetadata(dir, meta); err != nil {
		return "", err
	}
	return path, nil
}

// WriteMetadata writes the metadata sidecar atomically.
func WriteMetadata(dir string, meta Metadata) error {
	if err := checkComponent("filename", meta.Filename); err != nil {
		return err
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("cache: encode metadata: %w", err)
	}
	data = append(data, '\n')
	tmp, err := mktemp(dir, ".meta-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Discard()
		return fmt.Errorf("cache: write metadata for %s: %w", meta.Filename, err)
	}
	if err := tmp.Commit(MetaPath(dir, meta.Filename)); err != nil {
		return err
	}
	return nil
}

// Lookup searches the version directory for a cached artifact that satisfies
// match and whose bytes still agree with the recorded checksum. It returns
// ErrCacheMiss when nothing usable is cached.
func (m *Manager) Lookup(core, version string, match func(Metadata) bool) (Metadata, string, error) {
	dir, err := m.CoreVersionDir(core, version)
	if err != nil {
		return Metadata{}, "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Metadata{}, "", ErrCacheMiss
		}
		return Metadata{}, "", fmt.Errorf("cache: read %s: %w", dir, err)
	}

	metas := make([]Metadata, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), metaSuffix) {
			continue
		}
		meta, err := ReadMetadata(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		if match != nil && !match(meta) {
			continue
		}
		metas = append(metas, meta)
	}
	// Newest record first so a freshly downloaded build wins over an old one.
	sort.Slice(metas, func(i, j int) bool { return metas[i].FetchedAt > metas[j].FetchedAt })

	for _, meta := range metas {
		path := filepath.Join(dir, meta.Filename)
		ok, err := VerifyArtifact(path, meta)
		if err != nil || !ok {
			continue
		}
		return meta, path, nil
	}
	return Metadata{}, "", ErrCacheMiss
}

// ReadMetadata decodes a metadata sidecar file.
func ReadMetadata(path string) (Metadata, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Metadata{}, fmt.Errorf("cache: read metadata %s: %w", path, err)
	}
	var meta Metadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return Metadata{}, fmt.Errorf("cache: decode metadata %s: %w", path, err)
	}
	if meta.Filename == "" {
		return Metadata{}, fmt.Errorf("cache: metadata %s has no filename", path)
	}
	return meta, nil
}

// VerifyArtifact reports whether path still matches the recorded size and
// checksum. A missing file or an unsupported algorithm counts as a mismatch.
func VerifyArtifact(path string, meta Metadata) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("cache: stat %s: %w", path, err)
	}
	if info.IsDir() {
		return false, nil
	}
	if meta.Size > 0 && info.Size() != meta.Size {
		return false, nil
	}
	if meta.Checksum == "" {
		return true, nil
	}
	actual, err := HashFile(path, meta.HashAlgo)
	if err != nil {
		return false, err
	}
	return VerifyChecksum(meta.Checksum, actual), nil
}

// TempFile is an in-progress cache write staged inside the destination
// directory so Commit can rename it into place atomically.
type TempFile struct {
	f    *os.File
	path string

	mu   sync.Mutex
	done bool
}

// CreateTemp stages a new file in dir. The caller must Commit or Discard it.
func (m *Manager) CreateTemp(dir, pattern string) (*TempFile, error) {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("cache: prepare %s: %w", dir, err)
	}
	return mktemp(dir, pattern)
}

func mktemp(dir, pattern string) (*TempFile, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, fmt.Errorf("cache: create temp file in %s: %w", dir, err)
	}
	if err := f.Chmod(filePerm); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, fmt.Errorf("cache: chmod temp file %s: %w", f.Name(), err)
	}
	return &TempFile{f: f, path: f.Name()}, nil
}

// Write appends bytes to the staged file.
func (t *TempFile) Write(p []byte) (int, error) { return t.f.Write(p) }

// Path returns the staged file path.
func (t *TempFile) Path() string { return t.path }

// Chmod sets the file mode applied when the file is renamed into place.
func (t *TempFile) Chmod(mode os.FileMode) error {
	if err := t.f.Chmod(mode); err != nil {
		return fmt.Errorf("cache: chmod %s: %w", t.path, err)
	}
	return nil
}

// Commit flushes the staged bytes and renames them onto finalPath.
func (t *TempFile) Commit(finalPath string) error {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return errors.New("cache: temp file already finished")
	}
	t.done = true
	t.mu.Unlock()

	if err := t.f.Sync(); err != nil {
		_ = t.f.Close()
		_ = os.Remove(t.path)
		return fmt.Errorf("cache: sync %s: %w", t.path, err)
	}
	if err := t.f.Close(); err != nil {
		_ = os.Remove(t.path)
		return fmt.Errorf("cache: close %s: %w", t.path, err)
	}
	if err := os.Rename(t.path, finalPath); err != nil {
		_ = os.Remove(t.path)
		return fmt.Errorf("cache: rename %s to %s: %w", t.path, finalPath, err)
	}
	return nil
}

// Discard removes the staged file. It is safe to call after Commit.
func (t *TempFile) Discard() error {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return nil
	}
	t.done = true
	t.mu.Unlock()

	_ = t.f.Close()
	if err := os.Remove(t.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cache: remove %s: %w", t.path, err)
	}
	return nil
}

// Now returns the RFC3339 UTC timestamp recorded in metadata.
func Now() string { return time.Now().UTC().Format(time.RFC3339) }
