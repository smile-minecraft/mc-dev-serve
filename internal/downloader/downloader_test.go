package downloader

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

// routeTable keeps the mock routes behind a mutex so the server goroutines and
// the test goroutine never race while the table is being installed.
type routeTable struct {
	mu     sync.RWMutex
	routes map[string]http.HandlerFunc
}

func (r *routeTable) set(routes map[string]http.HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes = routes
}

func (r *routeTable) lookup(path string) (http.HandlerFunc, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	handler, ok := r.routes[path]
	return handler, ok
}

type requestCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *requestCounter) inc(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[path]++
}

func (c *requestCounter) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[path]
}

type testServer struct {
	base    string
	counter *requestCounter
}

// newTestServer starts a mock source API. build receives the server base URL so
// the routes can reference each other.
func newTestServer(t *testing.T, build func(base string) map[string]http.HandlerFunc) *testServer {
	t.Helper()
	counter := &requestCounter{counts: make(map[string]int)}
	table := &routeTable{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		counter.inc(r.URL.Path)
		handler, ok := table.lookup(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		handler(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	table.set(build(srv.URL))
	return &testServer{base: srv.URL, counter: counter}
}

func jsonHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func bytesHandler(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}
}

func newTestDownloader(t *testing.T, base string, opts ...func(*Options)) (*Downloader, *cache.Manager) {
	t.Helper()
	cacheMgr, err := cache.New(t.TempDir())
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	options := Options{
		Cache:              cacheMgr,
		Retry:              RetryPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond},
		VanillaManifestURL: base + "/mc/game/version_manifest_v2.json",
		PaperV3Base:        base + "/fill/v3",
		PaperV2Base:        base + "/api/v2",
		PurpurBase:         base + "/purpur/v2",
		GitHubAPIBase:      base + "/github",
	}
	for _, opt := range opts {
		opt(&options)
	}
	d, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d, cacheMgr
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}

func md5Hex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

// vanillaRoutes serves a one-version Piston Meta manifest.
func vanillaRoutes(payload []byte, version string) func(base string) map[string]http.HandlerFunc {
	return func(base string) map[string]http.HandlerFunc {
		manifest := fmt.Sprintf(
			`{"latest":{"release":%q,"snapshot":"24w14a"},"versions":[{"id":%q,"type":"release","url":"%s/mc/v/%s.json","sha1":"0000000000000000000000000000000000000000"}]}`,
			version, version, base, version)
		descriptor := fmt.Sprintf(
			`{"id":%q,"downloads":{"server":{"sha1":%q,"size":%d,"url":"%s/objects/server.jar"}}}`,
			version, sha1Hex(payload), len(payload), base)
		return map[string]http.HandlerFunc{
			"/mc/game/version_manifest_v2.json": jsonHandler(manifest),
			"/mc/v/" + version + ".json":        jsonHandler(descriptor),
			"/objects/server.jar":               bytesHandler(payload),
		}
	}
}

func TestFetchVanillaAndReuseCache(t *testing.T) {
	payload := []byte("vanilla server jar bytes")
	ts := newTestServer(t, vanillaRoutes(payload, "1.21.4"))
	d, _ := newTestDownloader(t, ts.base)

	spec := CoreSpec{Core: CoreVanilla, Version: "1.21.4"}
	fetched, err := d.FetchCore(context.Background(), spec)
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.CacheHit {
		t.Fatal("the first fetch must not be a cache hit")
	}
	if fetched.Artifact.Checksum != sha1Hex(payload) || fetched.Artifact.HashAlgo != cache.AlgoSHA1 {
		t.Fatalf("unexpected artifact: %+v", fetched.Artifact)
	}
	if filepath.Base(fetched.Path) != "server.jar" {
		t.Fatalf("unexpected filename %s", fetched.Path)
	}
	data, err := os.ReadFile(fetched.Path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != string(payload) {
		t.Fatalf("unexpected artifact content %q", data)
	}
	if fetched.Metadata.Size != int64(len(payload)) {
		t.Fatalf("metadata size = %d, want %d", fetched.Metadata.Size, len(payload))
	}

	manifestRequests := ts.counter.count("/mc/game/version_manifest_v2.json")
	again, err := d.FetchCore(context.Background(), spec)
	if err != nil {
		t.Fatalf("second FetchCore: %v", err)
	}
	if !again.CacheHit {
		t.Fatal("the second fetch must be a cache hit")
	}
	if again.Path != fetched.Path {
		t.Fatalf("cache hit path = %s, want %s", again.Path, fetched.Path)
	}
	if got := ts.counter.count("/mc/game/version_manifest_v2.json"); got != manifestRequests {
		t.Fatalf("a cache hit must not call the API again (manifest requests %d -> %d)", manifestRequests, got)
	}
	if got := ts.counter.count("/objects/server.jar"); got != 1 {
		t.Fatalf("expected exactly one download, saw %d", got)
	}
}

func TestFetchVanillaRejectsChecksumMismatch(t *testing.T) {
	payload := []byte("vanilla server jar bytes")
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		manifest := fmt.Sprintf(
			`{"latest":{"release":"1.21.4","snapshot":"24w14a"},"versions":[{"id":"1.21.4","type":"release","url":"%s/mc/v/1.21.4.json","sha1":"0000000000000000000000000000000000000000"}]}`,
			base)
		descriptor := fmt.Sprintf(
			`{"id":"1.21.4","downloads":{"server":{"sha1":%q,"size":%d,"url":"%s/objects/server.jar"}}}`,
			strings.Repeat("a", 40), len(payload), base)
		return map[string]http.HandlerFunc{
			"/mc/game/version_manifest_v2.json": jsonHandler(manifest),
			"/mc/v/1.21.4.json":                 jsonHandler(descriptor),
			"/objects/server.jar":               bytesHandler(payload),
		}
	})
	d, cacheMgr := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CoreVanilla, Version: "1.21.4"})
	if err == nil {
		t.Fatal("expected a checksum error")
	}
	var checksumErr *ChecksumError
	if !errors.As(err, &checksumErr) {
		t.Fatalf("expected a *ChecksumError, got %v", err)
	}
	if checksumErr.Expected != strings.Repeat("a", 40) || checksumErr.Actual != sha1Hex(payload) {
		t.Fatalf("unexpected checksum error details: %+v", checksumErr)
	}

	dir, err := cacheMgr.CoreVersionDir(CoreVanilla, "1.21.4")
	if err != nil {
		t.Fatalf("CoreVersionDir: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("a failed download must not leave files behind, found %d", len(entries))
	}
}

func TestFetchVanillaUnknownVersion(t *testing.T) {
	payload := []byte("vanilla server jar bytes")
	ts := newTestServer(t, vanillaRoutes(payload, "1.21.4"))
	d, _ := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CoreVanilla, Version: "1.9.9"})
	if err == nil {
		t.Fatal("expected an error for an unknown version")
	}
	if !strings.Contains(err.Error(), "1.9.9") {
		t.Fatalf("error should name the missing version: %v", err)
	}
	if got := ts.counter.count("/objects/server.jar"); got != 0 {
		t.Fatalf("no download should happen for an unknown version, saw %d", got)
	}
}

func TestFetchVanillaLatestUsesManifestRelease(t *testing.T) {
	payload := []byte("vanilla server jar bytes")
	ts := newTestServer(t, vanillaRoutes(payload, "1.21.4"))
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CoreVanilla, Version: LatestVersion})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Version != "1.21.4" {
		t.Fatalf("resolved version = %q, want 1.21.4", fetched.Artifact.Version)
	}
	if !strings.Contains(fetched.Path, filepath.Join("cores", "vanilla", "1.21.4")) {
		t.Fatalf("artifact should be cached under the resolved version: %s", fetched.Path)
	}
}

func TestFetchRetriesTransientFailures(t *testing.T) {
	payload := []byte("vanilla server jar bytes")
	var attempts int32
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		routes := vanillaRoutes(payload, "1.21.4")(base)
		routes["/objects/server.jar"] = func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&attempts, 1) < 3 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, "upstream is sad")
				return
			}
			_, _ = w.Write(payload)
		}
		return routes
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CoreVanilla, Version: "1.21.4"})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 3 {
		t.Fatalf("expected 3 attempts, saw %d", got)
	}
	data, err := os.ReadFile(fetched.Path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != string(payload) {
		t.Fatalf("unexpected artifact content %q", data)
	}
}

func TestFetchDoesNotRetryNotFound(t *testing.T) {
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{}
	})
	d, _ := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePaper, Version: "1.21.4"})
	if err == nil {
		t.Fatal("expected an error when no endpoint serves the version")
	}
	var statusErr *StatusError
	if !errors.As(err, &statusErr) {
		t.Fatalf("expected a *StatusError, got %v", err)
	}
	if statusErr.StatusCode != http.StatusNotFound {
		t.Fatalf("unexpected status %d", statusErr.StatusCode)
	}
	const buildsPath = "/fill/v3/projects/paper/versions/1.21.4/builds"
	if got := ts.counter.count(buildsPath); got != 1 {
		t.Fatalf("a 404 must not be retried, saw %d requests", got)
	}
	if got := ts.counter.count("/api/v2/projects/paper/versions/1.21.4/builds"); got != 1 {
		t.Fatalf("the legacy endpoint should be tried once, saw %d requests", got)
	}
}

func TestFetchStopsWhenContextIsCanceled(t *testing.T) {
	payload := []byte("vanilla server jar bytes")
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		routes := vanillaRoutes(payload, "1.21.4")(base)
		routes["/objects/server.jar"] = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}
		return routes
	})
	d, _ := newTestDownloader(t, ts.base, func(o *Options) {
		o.Retry = RetryPolicy{MaxAttempts: 10, BaseDelay: 200 * time.Millisecond, MaxDelay: time.Second}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := d.FetchCore(ctx, CoreSpec{Core: CoreVanilla, Version: "1.21.4"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected a context deadline error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("cancellation should stop the retry loop quickly, took %s", elapsed)
	}
}

func TestFetchCoreRejectsUnsupportedCore(t *testing.T) {
	d, _ := newTestDownloader(t, "http://127.0.0.1:1")
	if _, err := d.FetchCore(context.Background(), CoreSpec{Core: "fabric", Version: "1.21.4"}); err == nil {
		t.Fatal("expected an error for an unsupported core")
	}
	if _, err := d.FetchCore(context.Background(), CoreSpec{Core: ""}); err == nil {
		t.Fatal("expected an error for an empty core")
	}
	if _, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePaper, Version: "../escape"}); err == nil {
		t.Fatal("expected an error for an unsafe version component")
	}
}

func TestProvisionLinksCachedCoreIntoInstance(t *testing.T) {
	payload := []byte("vanilla server jar bytes")
	ts := newTestServer(t, vanillaRoutes(payload, "1.21.4"))
	d, _ := newTestDownloader(t, ts.base)

	dst := filepath.Join(t.TempDir(), "work", "instance-1", "server.jar")
	result, err := d.Provision(context.Background(), CoreSpec{Core: CoreVanilla, Version: "1.21.4"}, dst)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if result.LinkedPath != dst {
		t.Fatalf("linked path = %s, want %s", result.LinkedPath, dst)
	}

	cached, err := os.Stat(result.Path)
	if err != nil {
		t.Fatalf("stat cached artifact: %v", err)
	}
	linked, err := os.Lstat(dst)
	if err != nil {
		t.Fatalf("lstat provisioned artifact: %v", err)
	}
	if linked.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected a hardlink on the same filesystem, got a symlink")
	}
	if !os.SameFile(cached, linked) {
		t.Fatal("the provisioned file must share the cache inode")
	}

	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read provisioned artifact: %v", err)
	}
	if string(data) != string(payload) {
		t.Fatalf("unexpected provisioned content %q", data)
	}
	if got := ts.counter.count("/objects/server.jar"); got != 1 {
		t.Fatalf("expected exactly one download, saw %d", got)
	}

	if _, err := d.Provision(context.Background(), CoreSpec{Core: CoreVanilla, Version: "1.21.4"}, ""); err == nil {
		t.Fatal("expected an error for an empty destination")
	}
}

func TestConcurrentFetchDownloadsOnce(t *testing.T) {
	payload := []byte("paper server jar bytes")
	sum := sha256Hex(payload)
	const downloadPath = "/fill/v3/projects/paper/versions/1.21.4/builds/498/downloads/paper-1.21.4-498.jar"
	const buildsPath = "/fill/v3/projects/paper/versions/1.21.4/builds"

	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		builds := fmt.Sprintf(`[{"id":498,"channel":"STABLE","downloads":{"server:default":{"name":"paper-1.21.4-498.jar","checksums":{"sha256":%q}}}}]`, sum)
		return map[string]http.HandlerFunc{
			buildsPath: jsonHandler(builds),
			downloadPath: func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(10 * time.Millisecond)
				_, _ = w.Write(payload)
			},
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	const workers = 8
	paths := make([]string, workers)
	hits := make([]bool, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePaper, Version: "1.21.4"})
			if err != nil {
				t.Errorf("worker %d: %v", i, err)
				return
			}
			paths[i] = fetched.Path
			hits[i] = fetched.CacheHit
		}(i)
	}
	wg.Wait()

	for i := range paths {
		if paths[i] == "" {
			t.Fatalf("worker %d did not return a path", i)
		}
		if paths[i] != paths[0] {
			t.Fatalf("worker %d returned %s, want %s", i, paths[i], paths[0])
		}
	}
	if got := ts.counter.count(downloadPath); got != 1 {
		t.Fatalf("expected exactly one download, saw %d", got)
	}
	if got := ts.counter.count(buildsPath); got != 1 {
		t.Fatalf("expected exactly one resolution, saw %d", got)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != string(payload) {
		t.Fatalf("unexpected artifact content %q", data)
	}
	downloads := 0
	for _, hit := range hits {
		if !hit {
			downloads++
		}
	}
	if downloads != 1 {
		t.Fatalf("expected exactly one worker to download, saw %d", downloads)
	}
}
