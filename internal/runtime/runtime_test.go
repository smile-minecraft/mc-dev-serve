package runtime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

type tarEntry struct {
	Name string
	Body string
	Mode int64
	Dir  bool
	Link string
}

func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.Name}
		switch {
		case entry.Dir:
			header.Typeflag = tar.TypeDir
			header.Mode = 0o755
		case entry.Link != "":
			header.Typeflag = tar.TypeSymlink
			header.Linkname = entry.Link
			header.Mode = 0o777
		default:
			header.Typeflag = tar.TypeReg
			header.Mode = entry.Mode
			if header.Mode == 0 {
				header.Mode = 0o644
			}
			header.Size = int64(len(entry.Body))
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatalf("write header %s: %v", entry.Name, err)
		}
		if header.Typeflag == tar.TypeReg && entry.Body != "" {
			if _, err := tw.Write([]byte(entry.Body)); err != nil {
				t.Fatalf("write body %s: %v", entry.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// jreArchive builds a minimal Temurin style archive with a single top-level
// directory.
func jreArchive(t *testing.T) []byte {
	t.Helper()
	return buildTarGz(t, []tarEntry{
		{Name: "jdk-21.0.5+11-jre/", Dir: true},
		{Name: "jdk-21.0.5+11-jre/bin/", Dir: true},
		{Name: "jdk-21.0.5+11-jre/bin/java", Body: "#!/bin/sh\necho java\n", Mode: 0o755},
		{Name: "jdk-21.0.5+11-jre/lib/modules", Body: "modules"},
	})
}

type adoptiumMock struct {
	server   *httptest.Server
	archive  []byte
	checksum string
	semver   string

	mu      sync.Mutex
	counts  map[string]int
	queries map[string]string
}

func newAdoptiumMock(t *testing.T, archive []byte, checksum, semver string) *adoptiumMock {
	t.Helper()
	mock := &adoptiumMock{archive: archive, checksum: checksum, semver: semver, counts: make(map[string]int), queries: make(map[string]string)}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mock.mu.Lock()
		mock.counts[r.URL.Path]++
		mock.queries[r.URL.Path] = r.URL.RawQuery
		mock.mu.Unlock()

		switch {
		case r.URL.Path == "/archive.tar.gz":
			_, _ = w.Write(mock.archive)
		case strings.HasPrefix(r.URL.Path, "/v3/assets/latest/"):
			payload := fmt.Sprintf(
				`[{"binary":{"package":{"checksum":%q,"link":"http://%s/archive.tar.gz","name":"OpenJDK21U-jre.tar.gz","size":%d}},"release":{"name":"jdk-21.0.5+11-jre","semver":%q,"version":{"major":21}}}]`,
				mock.checksum, r.Host, len(mock.archive), mock.semver)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, payload)
		default:
			http.NotFound(w, r)
		}
	})
	mock.server = httptest.NewServer(mux)
	t.Cleanup(mock.server.Close)
	return mock
}

func (m *adoptiumMock) count(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counts[path]
}

func (m *adoptiumMock) query(path string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queries[path]
}

func noSystemJava(int) (string, int, bool) { return "", 0, false }

func newTestManager(t *testing.T, base string, opts ...func(*Options)) (*Manager, *cache.Manager) {
	t.Helper()
	cacheMgr, err := cache.New(t.TempDir())
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	options := Options{
		Cache:        cacheMgr,
		AdoptiumBase: base,
		Retry:        RetryPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond},
		SystemJava:   noSystemJava,
	}
	for _, opt := range opts {
		opt(&options)
	}
	mgr, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return mgr, cacheMgr
}

func TestMajorForMinecraftVersion(t *testing.T) {
	cases := []struct {
		version string
		want    int
	}{
		{"1.16.5", 8},
		{"1.17", 16},
		{"1.17.1", 16},
		{"1.18", 17},
		{"1.19.4", 17},
		{"1.20.4", 17},
		{"1.20.5", 21},
		{"1.20.6", 21},
		{"1.21.4", 21},
		{"24w14a", 21},
	}
	for _, tc := range cases {
		if got := MajorForMinecraftVersion(tc.version); got != tc.want {
			t.Fatalf("MajorForMinecraftVersion(%q) = %d, want %d", tc.version, got, tc.want)
		}
	}
	if got := ResolveMajor("1.21.4", 17); got != 17 {
		t.Fatalf("ResolveMajor override = %d, want 17", got)
	}
	if got := ResolveMajor("1.21.4", 0); got != 21 {
		t.Fatalf("ResolveMajor without override = %d, want 21", got)
	}
}

func TestParseJavaVersion(t *testing.T) {
	cases := []struct {
		version string
		want    int
		ok      bool
	}{
		{"1.8.0_392", 8, true},
		{"16.0.2", 16, true},
		{"17.0.9", 17, true},
		{"21.0.5", 21, true},
		{"21", 21, true},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseJavaVersion(tc.version)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseJavaVersion(%q) = (%d, %t), want (%d, %t)", tc.version, got, ok, tc.want, tc.ok)
		}
	}
}

func TestEnsureDownloadsAndExtractsJRE(t *testing.T) {
	archive := jreArchive(t)
	mock := newAdoptiumMock(t, archive, sha256Hex(archive), "21.0.5+11")
	mgr, cacheMgr := newTestManager(t, mock.server.URL)

	spec := Spec{Major: 21, OS: "linux", Arch: "amd64"}
	rt, err := mgr.Ensure(context.Background(), spec)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if rt.Source != SourceDownload {
		t.Fatalf("source = %q, want %q", rt.Source, SourceDownload)
	}
	if rt.Major != 21 {
		t.Fatalf("major = %d, want 21", rt.Major)
	}
	if rt.Version != "21.0.5+11" {
		t.Fatalf("version = %q, want 21.0.5+11", rt.Version)
	}

	wantHome := filepath.Join(cacheMgr.RuntimesDir(), "temurin-21-linux-amd64")
	if rt.Home != wantHome {
		t.Fatalf("home = %s, want %s", rt.Home, wantHome)
	}
	if rt.JavaPath != filepath.Join(wantHome, "bin", "java") {
		t.Fatalf("java path = %s", rt.JavaPath)
	}
	info, err := os.Stat(rt.JavaPath)
	if err != nil {
		t.Fatalf("stat java: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("java binary must be executable, got %v", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(wantHome, "lib", "modules")); err != nil {
		t.Fatalf("expected the archive contents to be unpacked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wantHome, markerFileName)); err != nil {
		t.Fatalf("expected a marker file: %v", err)
	}

	if got := mock.query("/v3/assets/latest/21/hotspot"); !strings.Contains(got, "architecture=x64") || !strings.Contains(got, "image_type=jre") ||
		!strings.Contains(got, "os=linux") || !strings.Contains(got, "vendor=eclipse") {
		t.Fatalf("unexpected adoptium query %q", got)
	}

	// Only the installed runtime may remain in the runtimes directory.
	entries, err := os.ReadDir(cacheMgr.RuntimesDir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "temurin-21-linux-amd64" {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("unexpected runtimes directory contents: %v", names)
	}

	apiCalls := mock.count("/v3/assets/latest/21/hotspot")
	archiveCalls := mock.count("/archive.tar.gz")

	again, err := mgr.Ensure(context.Background(), spec)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if again.Source != SourceCache {
		t.Fatalf("source = %q, want %q", again.Source, SourceCache)
	}
	if again.JavaPath != rt.JavaPath {
		t.Fatalf("java path = %s, want %s", again.JavaPath, rt.JavaPath)
	}
	if got := mock.count("/v3/assets/latest/21/hotspot"); got != apiCalls {
		t.Fatalf("a cached runtime must not call the API again (%d -> %d)", apiCalls, got)
	}
	if got := mock.count("/archive.tar.gz"); got != archiveCalls {
		t.Fatalf("a cached runtime must not download again (%d -> %d)", archiveCalls, got)
	}
}

func TestEnsureRejectsChecksumMismatch(t *testing.T) {
	archive := jreArchive(t)
	mock := newAdoptiumMock(t, archive, strings.Repeat("0", 64), "21.0.5+11")
	mgr, cacheMgr := newTestManager(t, mock.server.URL)

	_, err := mgr.Ensure(context.Background(), Spec{Major: 21, OS: "linux", Arch: "amd64"})
	var checksumErr *ChecksumError
	if !errors.As(err, &checksumErr) {
		t.Fatalf("expected a *ChecksumError, got %v", err)
	}
	if checksumErr.Actual != sha256Hex(archive) {
		t.Fatalf("unexpected actual checksum %q", checksumErr.Actual)
	}

	entries, err := os.ReadDir(cacheMgr.RuntimesDir())
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("a failed install must not leave files behind: %v", names)
	}
}

func TestEnsureReusesCompatibleSystemJava(t *testing.T) {
	mock := newAdoptiumMock(t, jreArchive(t), "", "")
	mgr, _ := newTestManager(t, mock.server.URL, func(o *Options) {
		o.SystemJava = func(major int) (string, int, bool) { return "/usr/lib/jvm/java-21/bin/java", 21, true }
	})

	rt, err := mgr.Ensure(context.Background(), Spec{Major: 21, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if rt.Source != SourceSystem {
		t.Fatalf("source = %q, want %q", rt.Source, SourceSystem)
	}
	if rt.JavaPath != "/usr/lib/jvm/java-21/bin/java" {
		t.Fatalf("java path = %s", rt.JavaPath)
	}
	if rt.Major != 21 {
		t.Fatalf("major = %d, want 21", rt.Major)
	}
	if got := mock.count("/v3/assets/latest/21/hotspot"); got != 0 {
		t.Fatalf("a compatible system JRE must not trigger a download, saw %d API calls", got)
	}
}

func TestEnsureIgnoresOutdatedSystemJava(t *testing.T) {
	archive := jreArchive(t)
	mock := newAdoptiumMock(t, archive, sha256Hex(archive), "21.0.5+11")
	mgr, _ := newTestManager(t, mock.server.URL, func(o *Options) {
		o.SystemJava = func(major int) (string, int, bool) { return "/usr/lib/jvm/java-17/bin/java", 17, true }
	})

	rt, err := mgr.Ensure(context.Background(), Spec{Major: 21, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if rt.Source != SourceDownload {
		t.Fatalf("source = %q, want %q", rt.Source, SourceDownload)
	}
	if rt.Major != 21 {
		t.Fatalf("major = %d, want 21", rt.Major)
	}
}

func TestEnsureConcurrentInstallsOnce(t *testing.T) {
	archive := jreArchive(t)
	mock := newAdoptiumMock(t, archive, sha256Hex(archive), "21.0.5+11")
	mgr, _ := newTestManager(t, mock.server.URL)

	const workers = 8
	paths := make([]string, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rt, err := mgr.Ensure(context.Background(), Spec{Major: 21, OS: "linux", Arch: "amd64"})
			if err != nil {
				t.Errorf("worker %d: %v", i, err)
				return
			}
			paths[i] = rt.JavaPath
		}(i)
	}
	wg.Wait()

	for i, path := range paths {
		if path == "" {
			t.Fatalf("worker %d did not return a java path", i)
		}
		if path != paths[0] {
			t.Fatalf("worker %d returned %s, want %s", i, path, paths[0])
		}
	}
	if got := mock.count("/v3/assets/latest/21/hotspot"); got != 1 {
		t.Fatalf("expected one API call, saw %d", got)
	}
	if got := mock.count("/archive.tar.gz"); got != 1 {
		t.Fatalf("expected one download, saw %d", got)
	}
}

func TestEnsureMapsArchitectureAndOS(t *testing.T) {
	cases := []struct {
		goos     string
		goarch   string
		wantArch string
		wantOS   string
	}{
		{"linux", "amd64", "x64", "linux"},
		{"linux", "arm64", "aarch64", "linux"},
		{"darwin", "arm64", "aarch64", "mac"},
		{"windows", "amd64", "x64", "windows"},
	}
	for _, tc := range cases {
		archive := jreArchive(t)
		mock := newAdoptiumMock(t, archive, sha256Hex(archive), "21.0.5+11")
		mgr, _ := newTestManager(t, mock.server.URL)

		if _, err := mgr.Ensure(context.Background(), Spec{Major: 21, OS: tc.goos, Arch: tc.goarch}); err != nil {
			t.Fatalf("Ensure(%s/%s): %v", tc.goos, tc.goarch, err)
		}
		query := mock.query("/v3/assets/latest/21/hotspot")
		if !strings.Contains(query, "architecture="+tc.wantArch) {
			t.Fatalf("%s/%s: query %q should request architecture=%s", tc.goos, tc.goarch, query, tc.wantArch)
		}
		if !strings.Contains(query, "os="+tc.wantOS) {
			t.Fatalf("%s/%s: query %q should request os=%s", tc.goos, tc.goarch, query, tc.wantOS)
		}
	}
}

func TestEnsureRejectsUnsupportedPlatform(t *testing.T) {
	mgr, _ := newTestManager(t, "http://127.0.0.1:1")
	if _, err := mgr.Ensure(context.Background(), Spec{Major: 21, OS: "plan9", Arch: "amd64"}); err == nil {
		t.Fatal("expected an error for an unsupported OS")
	}
	if _, err := mgr.Ensure(context.Background(), Spec{Major: 21, OS: "linux", Arch: "mips"}); err == nil {
		t.Fatal("expected an error for an unsupported architecture")
	}
	if _, err := mgr.Ensure(context.Background(), Spec{Major: 3, OS: "linux", Arch: "amd64"}); err == nil {
		t.Fatal("expected an error for an unsupported major version")
	}
}

func TestExtractTarGzRejectsPathTraversal(t *testing.T) {
	archive := buildTarGz(t, []tarEntry{
		{Name: "../../evil.txt", Body: "pwned"},
	})
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "evil.tar.gz")
	if err := os.WriteFile(archivePath, archive, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	dest := filepath.Join(dir, "dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatalf("mkdir dest: %v", err)
	}

	if err := extractTarGz(archivePath, dest); err == nil {
		t.Fatal("expected a path traversal to be rejected")
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive entry escaped the destination: %v", err)
	}
}

func TestExtractTarGzRejectsAbsolutePath(t *testing.T) {
	archive := buildTarGz(t, []tarEntry{
		{Name: "/etc/evil.conf", Body: "pwned"},
	})
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "abs.tar.gz")
	if err := os.WriteFile(archivePath, archive, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	dest := filepath.Join(dir, "dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatalf("mkdir dest: %v", err)
	}
	if err := extractTarGz(archivePath, dest); err == nil {
		t.Fatal("expected an absolute entry to be rejected")
	}
}

func TestExtractTarGzRejectsEscapingSymlink(t *testing.T) {
	archive := buildTarGz(t, []tarEntry{
		{Name: "jdk/", Dir: true},
		{Name: "jdk/bin/", Dir: true},
		{Name: "jdk/bin/evil", Link: "../../../../etc/passwd"},
	})
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "link.tar.gz")
	if err := os.WriteFile(archivePath, archive, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	dest := filepath.Join(dir, "dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatalf("mkdir dest: %v", err)
	}
	if err := extractTarGz(archivePath, dest); err == nil {
		t.Fatal("expected a symlink escaping the destination to be rejected")
	}
}

func TestExtractTarGzStripsTopLevelDirectory(t *testing.T) {
	archive := jreArchive(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "jre.tar.gz")
	if err := os.WriteFile(archivePath, archive, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	dest := filepath.Join(dir, "dest")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatalf("mkdir dest: %v", err)
	}
	if err := extractTarGz(archivePath, dest); err != nil {
		t.Fatalf("extractTarGz: %v", err)
	}
	info, err := os.Stat(filepath.Join(dest, "bin", "java"))
	if err != nil {
		t.Fatalf("expected bin/java at the extraction root: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected an executable mode, got %v", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dest, "jdk-21.0.5+11-jre")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the top-level directory should be stripped: %v", err)
	}
}
