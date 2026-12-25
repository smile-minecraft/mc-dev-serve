package downloader

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

func TestFetchPaperV3PrefersStableBuild(t *testing.T) {
	payload := []byte("paper 498 jar")
	sum := sha256Hex(payload)
	const buildsPath = "/fill/v3/projects/paper/versions/1.21.4/builds"
	const downloadPath = "/fill/v3/projects/paper/versions/1.21.4/builds/498/downloads/paper-1.21.4-498.jar"

	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		builds := fmt.Sprintf(`[
            {"id":498,"channel":"STABLE","downloads":{"server:default":{"name":"paper-1.21.4-498.jar","checksums":{"sha256":%q}}}},
            {"id":499,"channel":"EXPERIMENTAL","downloads":{"server:default":{"name":"paper-1.21.4-499.jar","checksums":{"sha256":%q}}}}
        ]`, sum, strings.Repeat("b", 64))
		return map[string]http.HandlerFunc{
			buildsPath:   jsonHandler(builds),
			downloadPath: bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePaper, Version: "1.21.4"})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Build != "498" {
		t.Fatalf("build = %q, want 498", fetched.Artifact.Build)
	}
	if fetched.Artifact.HashAlgo != cache.AlgoSHA256 {
		t.Fatalf("hash algorithm = %q, want sha256", fetched.Artifact.HashAlgo)
	}
	if filepath.Base(fetched.Path) != "paper-1.21.4-498.jar" {
		t.Fatalf("unexpected filename %s", fetched.Path)
	}
	data, err := os.ReadFile(fetched.Path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != string(payload) {
		t.Fatalf("unexpected artifact content %q", data)
	}
}

func TestFetchPaperExplicitBuild(t *testing.T) {
	payload := []byte("paper 499 jar")
	sum := sha256Hex(payload)
	const buildsPath = "/fill/v3/projects/paper/versions/1.21.4/builds"
	const downloadPath = "/fill/v3/projects/paper/versions/1.21.4/builds/499/downloads/paper-1.21.4-499.jar"

	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		builds := fmt.Sprintf(`[
            {"id":498,"channel":"STABLE","downloads":{"server:default":{"name":"paper-1.21.4-498.jar","checksums":{"sha256":%q}}}},
            {"id":499,"channel":"EXPERIMENTAL","downloads":{"server:default":{"name":"paper-1.21.4-499.jar","checksums":{"sha256":%q}}}}
        ]`, strings.Repeat("b", 64), sum)
		return map[string]http.HandlerFunc{
			buildsPath:   jsonHandler(builds),
			downloadPath: bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePaper, Version: "1.21.4", Build: "499"})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Build != "499" {
		t.Fatalf("build = %q, want 499", fetched.Artifact.Build)
	}
}

func TestFetchPaperUnknownBuild(t *testing.T) {
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		builds := fmt.Sprintf(`[{"id":498,"channel":"STABLE","downloads":{"server:default":{"name":"paper-1.21.4-498.jar","checksums":{"sha256":%q}}}}]`, strings.Repeat("b", 64))
		return map[string]http.HandlerFunc{
			"/fill/v3/projects/paper/versions/1.21.4/builds": jsonHandler(builds),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePaper, Version: "1.21.4", Build: "999"})
	if err == nil {
		t.Fatal("expected an error for an unknown build")
	}
	if !strings.Contains(err.Error(), "999") {
		t.Fatalf("error should name the missing build: %v", err)
	}
}

func TestFetchPaperFallsBackToLegacyV2(t *testing.T) {
	payload := []byte("paper v2 jar")
	sum := sha256Hex(payload)
	const buildsPath = "/api/v2/projects/paper/versions/1.21.4/builds"
	const downloadPath = "/api/v2/projects/paper/versions/1.21.4/builds/77/downloads/paper-1.21.4-77.jar"

	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		builds := fmt.Sprintf(`{"project_id":"paper","version":"1.21.4","builds":[{"build":77,"channel":"default","downloads":{"application":{"name":"paper-1.21.4-77.jar","sha256":%q}}}]}`, sum)
		return map[string]http.HandlerFunc{
			buildsPath:   jsonHandler(builds),
			downloadPath: bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePaper, Version: "1.21.4"})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Build != "77" {
		t.Fatalf("build = %q, want 77", fetched.Artifact.Build)
	}
	if got := ts.counter.count("/fill/v3/projects/paper/versions/1.21.4/builds"); got != 1 {
		t.Fatalf("the v3 endpoint should be tried once, saw %d", got)
	}
	if got := ts.counter.count(buildsPath); got != 1 {
		t.Fatalf("the v2 endpoint should be tried once, saw %d", got)
	}
}

func TestFetchPaperLatestVersion(t *testing.T) {
	payload := []byte("paper latest jar")
	sum := sha256Hex(payload)
	const versionsPath = "/fill/v3/projects/folia"
	const buildsPath = "/fill/v3/projects/folia/versions/1.21.4/builds"
	const downloadPath = "/fill/v3/projects/folia/versions/1.21.4/builds/5/downloads/folia-1.21.4-5.jar"

	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		project := `{"project":{"id":"folia"},"versions":{"1.21.1":["1.21.1"],"1.21.4":["1.21.4"]}}`
		builds := fmt.Sprintf(`[{"id":5,"channel":"STABLE","downloads":{"server:default":{"name":"folia-1.21.4-5.jar","checksums":{"sha256":%q}}}}]`, sum)
		return map[string]http.HandlerFunc{
			versionsPath: jsonHandler(project),
			buildsPath:   jsonHandler(builds),
			downloadPath: bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CoreFolia, Version: LatestVersion})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Version != "1.21.4" {
		t.Fatalf("resolved version = %q, want 1.21.4", fetched.Artifact.Version)
	}
	if fetched.Artifact.Core != CoreFolia {
		t.Fatalf("core = %q, want folia", fetched.Artifact.Core)
	}
}

func TestFetchVelocityUsesProjectEndpoint(t *testing.T) {
	payload := []byte("velocity proxy jar")
	sum := sha256Hex(payload)
	const buildsPath = "/fill/v3/projects/velocity/versions/3.4.0-SNAPSHOT/builds"
	const downloadPath = "/fill/v3/projects/velocity/versions/3.4.0-SNAPSHOT/builds/12/downloads/velocity-3.4.0-SNAPSHOT-12.jar"

	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		builds := fmt.Sprintf(`[{"id":12,"channel":"STABLE","downloads":{"server:default":{"name":"velocity-3.4.0-SNAPSHOT-12.jar","checksums":{"sha256":%q}}}}]`, sum)
		return map[string]http.HandlerFunc{
			buildsPath:   jsonHandler(builds),
			downloadPath: bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CoreVelocity, Version: "3.4.0-SNAPSHOT"})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if filepath.Base(fetched.Path) != "velocity-3.4.0-SNAPSHOT-12.jar" {
		t.Fatalf("unexpected filename %s", fetched.Path)
	}
}

func TestFetchPurpur(t *testing.T) {
	payload := []byte("purpur jar")
	const downloadPath = "/purpur/v2/purpur/1.21.4/2062/download"

	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{
			"/purpur/v2/purpur/1.21.4":      jsonHandler(`{"project":"purpur","version":"1.21.4","builds":{"latest":"2062","all":["2061","2062"]}}`),
			"/purpur/v2/purpur/1.21.4/2062": jsonHandler(fmt.Sprintf(`{"project":"purpur","version":"1.21.4","build":"2062","md5":%q}`, md5Hex(payload))),
			downloadPath:                    bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePurpur, Version: "1.21.4"})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Build != "2062" {
		t.Fatalf("build = %q, want 2062", fetched.Artifact.Build)
	}
	if fetched.Artifact.HashAlgo != cache.AlgoMD5 {
		t.Fatalf("hash algorithm = %q, want md5", fetched.Artifact.HashAlgo)
	}
	if filepath.Base(fetched.Path) != "purpur-1.21.4-2062.jar" {
		t.Fatalf("unexpected filename %s", fetched.Path)
	}
	data, err := os.ReadFile(fetched.Path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != string(payload) {
		t.Fatalf("unexpected artifact content %q", data)
	}
}

func TestFetchPurpurRejectsChecksumMismatch(t *testing.T) {
	payload := []byte("purpur jar")
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{
			"/purpur/v2/purpur/1.21.4":               jsonHandler(`{"project":"purpur","version":"1.21.4","builds":{"latest":"2062"}}`),
			"/purpur/v2/purpur/1.21.4/2062":          jsonHandler(`{"build":"2062","md5":"ffffffffffffffffffffffffffffffff"}`),
			"/purpur/v2/purpur/1.21.4/2062/download": bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePurpur, Version: "1.21.4"})
	var checksumErr *ChecksumError
	if !errors.As(err, &checksumErr) {
		t.Fatalf("expected a *ChecksumError, got %v", err)
	}
	if checksumErr.Algo != cache.AlgoMD5 {
		t.Fatalf("algo = %q, want md5", checksumErr.Algo)
	}
}

// pumpkinRoutes serves a release with one asset per platform.
func pumpkinRoutes(payload []byte) func(base string) map[string]http.HandlerFunc {
	return func(base string) map[string]http.HandlerFunc {
		release := fmt.Sprintf(`{
            "tag_name":"v1.0.0",
            "assets":[
                {"name":"pumpkin-linux-x86_64","browser_download_url":"%s/dl/pumpkin-linux-x86_64","digest":"sha256:%s","size":%d},
                {"name":"pumpkin-linux-aarch64","browser_download_url":"%s/dl/pumpkin-linux-aarch64","digest":"sha256:%s","size":%d},
                {"name":"pumpkin-macos-aarch64","browser_download_url":"%s/dl/pumpkin-macos-aarch64","digest":"sha256:%s","size":%d},
                {"name":"checksums.txt","browser_download_url":"%s/dl/checksums.txt"}
            ]
        }`, base, sha256Hex(payload), len(payload),
			base, sha256Hex(payload), len(payload),
			base, sha256Hex(payload), len(payload),
			base)
		return map[string]http.HandlerFunc{
			"/github/repos/Pumpkin-MC/Pumpkin/releases/latest": jsonHandler(release),
			"/dl/pumpkin-linux-x86_64":                         bytesHandler(payload),
			"/dl/pumpkin-linux-aarch64":                        bytesHandler(payload),
			"/dl/pumpkin-macos-aarch64":                        bytesHandler(payload),
			"/dl/checksums.txt":                                jsonHandler(sha256Hex(payload) + "  pumpkin-linux-x86_64\n"),
		}
	}
}

func TestFetchPumpkinSelectsTargetArchitecture(t *testing.T) {
	payload := []byte("pumpkin server binary")
	ts := newTestServer(t, pumpkinRoutes(payload))
	d, _ := newTestDownloader(t, ts.base)

	amd64, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePumpkin, Version: LatestVersion, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("FetchCore linux/amd64: %v", err)
	}
	if filepath.Base(amd64.Path) != "pumpkin-linux-x86_64" {
		t.Fatalf("linux/amd64 picked %s", amd64.Path)
	}
	if !amd64.Artifact.Executable {
		t.Fatal("pumpkin binaries must be marked executable")
	}
	if amd64.Artifact.Version != "v1.0.0" {
		t.Fatalf("resolved version = %q, want v1.0.0", amd64.Artifact.Version)
	}
	info, err := os.Stat(amd64.Path)
	if err != nil {
		t.Fatalf("stat artifact: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected an executable mode, got %v", info.Mode().Perm())
	}

	arm64, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePumpkin, Version: LatestVersion, OS: "linux", Arch: "arm64"})
	if err != nil {
		t.Fatalf("FetchCore linux/arm64: %v", err)
	}
	if filepath.Base(arm64.Path) != "pumpkin-linux-aarch64" {
		t.Fatalf("linux/arm64 picked %s", arm64.Path)
	}
	if amd64.Path == arm64.Path {
		t.Fatal("different architectures must not resolve to the same file")
	}

	// Resolving "latest" always needs the releases API, but the binary itself
	// must come from the cache.
	before := ts.counter.count("/dl/pumpkin-linux-x86_64")
	again, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePumpkin, Version: LatestVersion, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("second FetchCore: %v", err)
	}
	if !again.CacheHit {
		t.Fatal("expected a cache hit for the same platform")
	}
	if again.Path != amd64.Path {
		t.Fatalf("cache hit path = %s, want %s", again.Path, amd64.Path)
	}
	if got := ts.counter.count("/dl/pumpkin-linux-x86_64"); got != before {
		t.Fatalf("a cache hit must not download again (%d -> %d)", before, got)
	}
}

func TestFetchPumpkinUsesChecksumFileWhenDigestIsMissing(t *testing.T) {
	payload := []byte("pumpkin server binary")
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		release := fmt.Sprintf(`{
            "tag_name":"v1.0.0",
            "assets":[
                {"name":"pumpkin-linux-x86_64","browser_download_url":"%s/dl/pumpkin-linux-x86_64"},
                {"name":"SHA256SUMS","browser_download_url":"%s/dl/SHA256SUMS"}
            ]
        }`, base, base)
		return map[string]http.HandlerFunc{
			"/github/repos/Pumpkin-MC/Pumpkin/releases/latest": jsonHandler(release),
			"/dl/pumpkin-linux-x86_64":                         bytesHandler(payload),
			"/dl/SHA256SUMS":                                   jsonHandler(sha256Hex(payload) + "  pumpkin-linux-x86_64\n"),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	fetched, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePumpkin, Version: LatestVersion, OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Checksum != sha256Hex(payload) {
		t.Fatalf("checksum = %q, want %q", fetched.Artifact.Checksum, sha256Hex(payload))
	}
	if fetched.Artifact.HashAlgo != cache.AlgoSHA256 {
		t.Fatalf("hash algorithm = %q, want sha256", fetched.Artifact.HashAlgo)
	}
}

func TestFetchPumpkinRejectsChecksumMismatch(t *testing.T) {
	payload := []byte("pumpkin server binary")
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		release := fmt.Sprintf(`{
            "tag_name":"v1.0.0",
            "assets":[
                {"name":"pumpkin-linux-x86_64","browser_download_url":"%s/dl/pumpkin-linux-x86_64","digest":"sha256:%s"}
            ]
        }`, base, strings.Repeat("c", 64))
		return map[string]http.HandlerFunc{
			"/github/repos/Pumpkin-MC/Pumpkin/releases/latest": jsonHandler(release),
			"/dl/pumpkin-linux-x86_64":                         bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePumpkin, Version: LatestVersion, OS: "linux", Arch: "amd64"})
	var checksumErr *ChecksumError
	if !errors.As(err, &checksumErr) {
		t.Fatalf("expected a *ChecksumError, got %v", err)
	}
}

func TestFetchPumpkinReportsUnsupportedPlatform(t *testing.T) {
	payload := []byte("pumpkin server binary")
	ts := newTestServer(t, pumpkinRoutes(payload))
	d, _ := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePumpkin, Version: LatestVersion, OS: "plan9", Arch: "amd64"})
	if err == nil {
		t.Fatal("expected an error for an unsupported target OS")
	}
	if !strings.Contains(err.Error(), "plan9") {
		t.Fatalf("error should name the platform: %v", err)
	}
}

func TestFetchPumpkinNoMatchingAsset(t *testing.T) {
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		release := fmt.Sprintf(`{"tag_name":"v1.0.0","assets":[{"name":"pumpkin-linux-x86_64","browser_download_url":"%s/dl/pumpkin-linux-x86_64"}]}`, base)
		return map[string]http.HandlerFunc{
			"/github/repos/Pumpkin-MC/Pumpkin/releases/latest": jsonHandler(release),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	_, err := d.FetchCore(context.Background(), CoreSpec{Core: CorePumpkin, Version: LatestVersion, OS: "linux", Arch: "arm64"})
	if err == nil {
		t.Fatal("expected an error when no asset matches the platform")
	}
	if !strings.Contains(err.Error(), "pumpkin-linux-x86_64") {
		t.Fatalf("error should list the available assets: %v", err)
	}
}

func TestFetchPumpkinSpecificTag(t *testing.T) {
	payload := []byte("pumpkin server binary")
	ts := newTestServer(t, func(base string) map[string]http.HandlerFunc {
		release := fmt.Sprintf(`{"tag_name":"v0.9.0","assets":[{"name":"pumpkin-linux-x86_64","browser_download_url":"%s/dl/pumpkin-linux-x86_64","digest":"sha256:%s"}]}`, base, sha256Hex(payload))
		return map[string]http.HandlerFunc{
			"/github/repos/Pumpkin-MC/Pumpkin/releases/tags/v0.9.0": jsonHandler(release),
			"/dl/pumpkin-linux-x86_64":                              bytesHandler(payload),
		}
	})
	d, _ := newTestDownloader(t, ts.base)

	spec := CoreSpec{Core: CorePumpkin, Version: "v0.9.0", OS: "linux", Arch: "amd64"}
	fetched, err := d.FetchCore(context.Background(), spec)
	if err != nil {
		t.Fatalf("FetchCore: %v", err)
	}
	if fetched.Artifact.Version != "v0.9.0" {
		t.Fatalf("version = %q, want v0.9.0", fetched.Artifact.Version)
	}

	// A pinned tag is fully cacheable: no API call and no download on reuse.
	const tagPath = "/github/repos/Pumpkin-MC/Pumpkin/releases/tags/v0.9.0"
	before := ts.counter.count(tagPath)
	again, err := d.FetchCore(context.Background(), spec)
	if err != nil {
		t.Fatalf("second FetchCore: %v", err)
	}
	if !again.CacheHit {
		t.Fatal("expected a cache hit for a pinned tag")
	}
	if got := ts.counter.count(tagPath); got != before {
		t.Fatalf("a cache hit must not call the releases API (%d -> %d)", before, got)
	}
	if got := ts.counter.count("/dl/pumpkin-linux-x86_64"); got != 1 {
		t.Fatalf("expected exactly one download, saw %d", got)
	}
}

func TestSelectPumpkinAsset(t *testing.T) {
	assets := []githubAsset{
		{Name: "pumpkin-linux-x86_64"},
		{Name: "pumpkin-linux-aarch64"},
		{Name: "pumpkin-macos-aarch64"},
		{Name: "pumpkin-windows-x86_64.exe"},
		{Name: "checksums.txt"},
	}
	cases := []struct {
		goos   string
		goarch string
		want   string
	}{
		{"linux", "amd64", "pumpkin-linux-x86_64"},
		{"linux", "arm64", "pumpkin-linux-aarch64"},
		{"darwin", "arm64", "pumpkin-macos-aarch64"},
		{"windows", "amd64", "pumpkin-windows-x86_64.exe"},
	}
	for _, tc := range cases {
		got, err := selectPumpkinAsset(assets, tc.goos, tc.goarch)
		if err != nil {
			t.Fatalf("selectPumpkinAsset(%s/%s): %v", tc.goos, tc.goarch, err)
		}
		if got.Name != tc.want {
			t.Fatalf("selectPumpkinAsset(%s/%s) = %s, want %s", tc.goos, tc.goarch, got.Name, tc.want)
		}
	}
	if _, err := selectPumpkinAsset(assets, "linux", "mips"); err == nil {
		t.Fatal("expected an error for an unsupported architecture")
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.21.4", "1.21.4", 0},
		{"1.21.4", "1.21.1", 1},
		{"1.9", "1.10", -1},
		{"1.21", "1.21.4", -1},
		{"1.21.4", "1.20.6", 1},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Fatalf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	if got := latestVersionString([]string{"1.21.1", "1.21.4", "1.20.6"}); got != "1.21.4" {
		t.Fatalf("latestVersionString = %q, want 1.21.4", got)
	}
}

func TestParseDigest(t *testing.T) {
	sum := strings.Repeat("a", 64)
	algo, got, ok := parseDigest("sha256:" + sum)
	if !ok || algo != cache.AlgoSHA256 || got != sum {
		t.Fatalf("parseDigest returned algo=%q sum=%q ok=%t", algo, got, ok)
	}
	if _, _, ok := parseDigest("sha512:" + sum); ok {
		t.Fatal("unsupported algorithms must be ignored")
	}
	if _, _, ok := parseDigest(""); ok {
		t.Fatal("an empty digest must be ignored")
	}
}

func TestFindChecksumLine(t *testing.T) {
	const sum = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	body := "# generated\n" + sum + "  pumpkin-linux-x86_64\nother  pumpkin-linux-aarch64\n"
	if got := findChecksumLine(body, "pumpkin-linux-x86_64"); got != sum {
		t.Fatalf("findChecksumLine = %q, want %q", got, sum)
	}
	if got := findChecksumLine(body, "pumpkin-linux-aarch64"); got != "" {
		t.Fatalf("a non hex digest must be ignored, got %q", got)
	}
	if got := findChecksumLine(sum, "pumpkin-linux-x86_64"); got != sum {
		t.Fatalf("a bare digest line should be accepted, got %q", got)
	}
}
