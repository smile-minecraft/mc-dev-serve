package cache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	m, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m
}

func TestNewCreatesLayout(t *testing.T) {
	m := newTestManager(t)
	for _, dir := range []string{m.Root(), m.CoresDir(), m.RuntimesDir()} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
	}
}

func TestCoreVersionDirRejectsUnsafeComponents(t *testing.T) {
	m := newTestManager(t)
	cases := []struct {
		name    string
		core    string
		version string
	}{
		{"empty core", "", "1.21.4"},
		{"empty version", "paper", ""},
		{"separator in version", "paper", "1.21.4/../../etc"},
		{"parent reference", "paper", ".."},
		{"dot component", "paper", "."},
		{"backslash", "paper", "1.21\\4"},
		{"space", "paper", "1.21 4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := m.CoreVersionDir(tc.core, tc.version); err == nil {
				t.Fatalf("expected an error for core=%q version=%q", tc.core, tc.version)
			}
		})
	}
}

func TestStoreArtifactAndLookup(t *testing.T) {
	m := newTestManager(t)
	dir, err := m.CoreVersionDir("paper", "1.21.4")
	if err != nil {
		t.Fatalf("CoreVersionDir: %v", err)
	}

	payload := []byte("paper server jar")
	sum, err := HashReader(strings.NewReader(string(payload)), AlgoSHA256)
	if err != nil {
		t.Fatalf("HashReader: %v", err)
	}

	tmp, err := m.CreateTemp(dir, ".download-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		t.Fatalf("Write: %v", err)
	}

	meta := Metadata{
		Core:     "paper",
		Version:  "1.21.4",
		Build:    "123",
		Filename: "paper-1.21.4-123.jar",
		URL:      "https://example.test/paper-1.21.4-123.jar",
		Checksum: sum,
		HashAlgo: AlgoSHA256,
	}
	path, err := m.StoreArtifact(dir, meta, tmp)
	if err != nil {
		t.Fatalf("StoreArtifact: %v", err)
	}
	if filepath.Base(path) != meta.Filename {
		t.Fatalf("unexpected artifact path %s", path)
	}

	got, gotPath, err := m.Lookup("paper", "1.21.4", func(meta Metadata) bool { return meta.Build == "123" })
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if gotPath != path {
		t.Fatalf("Lookup path = %s, want %s", gotPath, path)
	}
	if got.Checksum != sum || got.HashAlgo != AlgoSHA256 || got.Size != int64(len(payload)) {
		t.Fatalf("unexpected metadata: %+v", got)
	}

	if _, _, err := m.Lookup("paper", "1.21.4", func(meta Metadata) bool { return meta.Build == "999" }); !errors.Is(err, ErrCacheMiss) {
		t.Fatalf("expected a cache miss for a non matching filter, got %v", err)
	}
	if _, _, err := m.Lookup("paper", "1.20.4", nil); !errors.Is(err, ErrCacheMiss) {
		t.Fatalf("expected a cache miss for an unknown version, got %v", err)
	}
}

func TestLookupRejectsCorruptedFile(t *testing.T) {
	m := newTestManager(t)
	dir, err := m.CoreVersionDir("vanilla", "1.21.4")
	if err != nil {
		t.Fatalf("CoreVersionDir: %v", err)
	}

	payload := []byte("server jar bytes")
	sum, err := HashReader(strings.NewReader(string(payload)), AlgoSHA1)
	if err != nil {
		t.Fatalf("HashReader: %v", err)
	}
	tmp, err := m.CreateTemp(dir, ".download-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		t.Fatalf("Write: %v", err)
	}
	meta := Metadata{Core: "vanilla", Version: "1.21.4", Filename: "server.jar", Checksum: sum, HashAlgo: AlgoSHA1}
	path, err := m.StoreArtifact(dir, meta, tmp)
	if err != nil {
		t.Fatalf("StoreArtifact: %v", err)
	}

	// Same length, different bytes: only the checksum can catch this.
	corrupted := []byte("server JAR bytes")
	if len(corrupted) != len(payload) {
		t.Fatalf("test setup: corrupted payload must keep the size")
	}
	if err := os.WriteFile(path, corrupted, 0o644); err != nil {
		t.Fatalf("corrupt artifact: %v", err)
	}

	if _, _, err := m.Lookup("vanilla", "1.21.4", nil); !errors.Is(err, ErrCacheMiss) {
		t.Fatalf("expected a cache miss for a corrupted artifact, got %v", err)
	}
}

func TestTempFileDiscardLeavesNothingBehind(t *testing.T) {
	m := newTestManager(t)
	dir, err := m.CoreVersionDir("paper", "1.21.4")
	if err != nil {
		t.Fatalf("CoreVersionDir: %v", err)
	}
	tmp, err := m.CreateTemp(dir, ".download-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, err := tmp.Write([]byte("partial")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := tmp.Discard(); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if err := tmp.Discard(); err != nil {
		t.Fatalf("Discard must be idempotent: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected an empty directory, found %d entries", len(entries))
	}
	if err := tmp.Commit(filepath.Join(dir, "late.jar")); err == nil {
		t.Fatal("expected Commit after Discard to fail")
	}
}

func TestDoSerializesSameKey(t *testing.T) {
	m := newTestManager(t)
	const workers = 8

	var running int32
	var maxRunning int32
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := m.Do(context.Background(), "core:paper:1.21.4", func() error {
				current := atomic.AddInt32(&running, 1)
				for {
					max := atomic.LoadInt32(&maxRunning)
					if current <= max || atomic.CompareAndSwapInt32(&maxRunning, max, current) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
				atomic.AddInt32(&running, -1)
				return nil
			})
			if err != nil {
				t.Errorf("Do: %v", err)
			}
		}()
	}
	wg.Wait()

	if max := atomic.LoadInt32(&maxRunning); max != 1 {
		t.Fatalf("expected one critical section at a time, saw %d", max)
	}
}

func TestDoAllowsDifferentKeysInParallel(t *testing.T) {
	m := newTestManager(t)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var wg sync.WaitGroup

	for _, key := range []string{"a", "b"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			if err := m.Do(context.Background(), key, func() error {
				started <- struct{}{}
				<-release
				return nil
			}); err != nil {
				t.Errorf("Do: %v", err)
			}
		}(key)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("different keys were serialized")
		}
	}
	close(release)
	wg.Wait()
}

func TestDoHonorsContextWhileWaiting(t *testing.T) {
	m := newTestManager(t)
	hold := make(chan struct{})
	held := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := m.Do(context.Background(), "shared", func() error {
			close(held)
			<-hold
			return nil
		}); err != nil {
			t.Errorf("Do: %v", err)
		}
	}()
	<-held

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := m.Do(ctx, "shared", func() error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a context error while waiting for the lock, got %v", err)
	}

	close(hold)
	wg.Wait()

	// The lock must still be usable afterwards.
	if err := m.Do(context.Background(), "shared", func() error { return nil }); err != nil {
		t.Fatalf("Do after release: %v", err)
	}
}

func TestHashHelpers(t *testing.T) {
	cases := []struct {
		algo string
		want string
	}{
		{AlgoSHA256, "sha256"},
		{"SHA-256", "sha256"},
		{AlgoSHA1, "sha1"},
		{"MD5", "md5"},
	}
	for _, tc := range cases {
		if got := NormalizeAlgo(tc.algo); got != tc.want {
			t.Fatalf("NormalizeAlgo(%q) = %q, want %q", tc.algo, got, tc.want)
		}
		if _, err := NewHasher(tc.algo); err != nil {
			t.Fatalf("NewHasher(%q): %v", tc.algo, err)
		}
	}
	if _, err := NewHasher("crc32"); !errors.Is(err, ErrUnsupportedAlgo) {
		t.Fatalf("expected ErrUnsupportedAlgo, got %v", err)
	}

	sum, err := HashReader(strings.NewReader("abc"), AlgoSHA256)
	if err != nil {
		t.Fatalf("HashReader: %v", err)
	}
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if sum != want {
		t.Fatalf("HashReader = %s, want %s", sum, want)
	}
	if !VerifyChecksum("BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD", sum) {
		t.Fatal("checksum comparison must ignore case")
	}
	if VerifyChecksum("", sum) || VerifyChecksum(sum, "") {
		t.Fatal("an empty checksum must never verify")
	}
}

func TestVerifyArtifactHandlesMissingFile(t *testing.T) {
	ok, err := VerifyArtifact(filepath.Join(t.TempDir(), "missing.jar"), Metadata{Filename: "missing.jar"})
	if err != nil {
		t.Fatalf("VerifyArtifact: %v", err)
	}
	if ok {
		t.Fatal("a missing file must not verify")
	}
}
