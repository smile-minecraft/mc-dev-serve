package downloader

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

// maxChecksumFileBytes bounds how much of a release checksum file is read.
const maxChecksumFileBytes = 64 << 10

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Name    string        `json:"name"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
}

// resolvePumpkin resolves a PumpkinMC server binary from GitHub Releases. The
// asset is chosen from the target platform, so a linux/arm64 container gets the
// aarch64 build instead of the x86_64 one.
func (d *Downloader) resolvePumpkin(ctx context.Context, spec CoreSpec) (ResolvedArtifact, error) {
	base := trimBase(d.githubAPIBase)
	repo := strings.Trim(d.pumpkinRepo, "/")

	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", base, repo)
	if !isLatest(spec.Version) {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", base, repo, url.PathEscape(spec.Version))
	}

	var release githubRelease
	if err := d.getJSON(ctx, endpoint, &release); err != nil {
		return ResolvedArtifact{}, err
	}
	if release.TagName == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: %s returned a release without a tag name", endpoint)
	}

	asset, err := selectPumpkinAsset(release.Assets, spec.OS, spec.Arch)
	if err != nil {
		return ResolvedArtifact{}, fmt.Errorf("downloader: pumpkin %s: %w", release.TagName, err)
	}
	if asset.URL == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: pumpkin asset %s has no download URL", asset.Name)
	}

	checksum, algo, err := d.pumpkinChecksum(ctx, release.Assets, asset)
	if err != nil {
		return ResolvedArtifact{}, err
	}

	return ResolvedArtifact{
		Core:       CorePumpkin,
		Version:    release.TagName,
		URL:        asset.URL,
		Filename:   asset.Name,
		Checksum:   checksum,
		HashAlgo:   algo,
		Executable: true,
		OS:         spec.OS,
		Arch:       spec.Arch,
	}, nil
}

// selectPumpkinAsset picks the release asset that matches the target platform.
func selectPumpkinAsset(assets []githubAsset, goos, goarch string) (githubAsset, error) {
	osAliases := osAliasesFor(goos)
	if len(osAliases) == 0 {
		return githubAsset{}, fmt.Errorf("unsupported target OS %q", goos)
	}
	archAliases := archAliasesFor(goarch)
	if len(archAliases) == 0 {
		return githubAsset{}, fmt.Errorf("unsupported target architecture %q", goarch)
	}

	var best githubAsset
	bestScore := 0
	for _, asset := range assets {
		name := strings.ToLower(asset.Name)
		if isChecksumAsset(name) {
			continue
		}
		score := 0
		if containsAny(name, osAliases) {
			score += 2
		}
		if containsAny(name, archAliases) {
			score += 2
		}
		if score == 4 && strings.Contains(name, "pumpkin") {
			score++
		}
		if score > bestScore {
			best, bestScore = asset, score
		}
	}
	if bestScore < 4 {
		names := make([]string, 0, len(assets))
		for _, asset := range assets {
			names = append(names, asset.Name)
		}
		return githubAsset{}, fmt.Errorf("no release asset matches %s/%s (available: %s)", goos, goarch, strings.Join(names, ", "))
	}
	return best, nil
}

func osAliasesFor(goos string) []string {
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "linux":
		return []string{"linux"}
	case "darwin":
		return []string{"darwin", "macos", "osx"}
	case "windows":
		return []string{"windows", "win64", "win32"}
	case "freebsd":
		return []string{"freebsd"}
	default:
		return nil
	}
}

func archAliasesFor(goarch string) []string {
	switch strings.ToLower(strings.TrimSpace(goarch)) {
	case "amd64":
		return []string{"x86_64", "x86-64", "amd64", "x64"}
	case "arm64":
		return []string{"aarch64", "arm64", "armv8"}
	case "arm":
		return []string{"armv7", "armhf", "arm"}
	case "386":
		return []string{"i686", "i386"}
	default:
		return nil
	}
}

func containsAny(name string, aliases []string) bool {
	for _, alias := range aliases {
		if strings.Contains(name, alias) {
			return true
		}
	}
	return false
}

func isChecksumAsset(name string) bool {
	lower := strings.ToLower(name)
	for _, suffix := range []string{".sha256", ".sha256sum", ".sha512", ".md5", ".asc", ".sig", ".pem", ".txt", ".json", ".sbom"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return strings.Contains(lower, "checksum") || strings.Contains(lower, "sha256sum")
}

// pumpkinChecksum returns the checksum published for asset, either from the
// release digest or from a sibling checksum file. An empty checksum means the
// release publishes none and the download is not verified.
func (d *Downloader) pumpkinChecksum(ctx context.Context, assets []githubAsset, asset githubAsset) (string, string, error) {
	if algo, sum, ok := parseDigest(asset.Digest); ok {
		return sum, algo, nil
	}

	for _, candidate := range checksumCandidates(assets, asset.Name) {
		if candidate.URL == "" {
			continue
		}
		resp, err := d.get(ctx, candidate.URL)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", "", ctxErr
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxChecksumFileBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			continue
		}
		if sum := findChecksumLine(string(body), asset.Name); sum != "" {
			return sum, checksumAlgoFor(candidate.Name), nil
		}
	}
	return "", "", nil
}

// parseDigest splits a GitHub asset digest such as "sha256:abc..." into its
// algorithm and hex value. Algorithms the cache cannot verify are ignored.
func parseDigest(digest string) (algo, sum string, ok bool) {
	algoPart, sumPart, found := strings.Cut(strings.TrimSpace(digest), ":")
	if !found {
		return "", "", false
	}
	normalized := cache.NormalizeAlgo(algoPart)
	switch normalized {
	case cache.AlgoSHA256, cache.AlgoSHA1, cache.AlgoMD5:
	default:
		return "", "", false
	}
	sumPart = strings.ToLower(strings.TrimSpace(sumPart))
	if !isHexString(sumPart) {
		return "", "", false
	}
	return normalized, sumPart, true
}

func checksumCandidates(assets []githubAsset, assetName string) []githubAsset {
	exact := make([]githubAsset, 0, 1)
	other := make([]githubAsset, 0, 2)
	lowerName := strings.ToLower(assetName)
	for _, asset := range assets {
		lower := strings.ToLower(asset.Name)
		if !isChecksumAsset(lower) {
			continue
		}
		if lower == lowerName+".sha256" || lower == lowerName+".sha256sum" || lower == lowerName+".md5" {
			exact = append(exact, asset)
			continue
		}
		if strings.Contains(lower, "checksum") || strings.Contains(lower, "sha256sum") || strings.HasSuffix(lower, ".sha256") || strings.HasSuffix(lower, ".md5") {
			other = append(other, asset)
		}
	}
	return append(exact, other...)
}

// findChecksumLine extracts the digest published for filename from a checksum
// file. It accepts "<hex>  <name>", "<hex> *<name>" and a bare digest line.
func findChecksumLine(body, filename string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		switch len(fields) {
		case 1:
			if isHexString(fields[0]) {
				return strings.ToLower(fields[0])
			}
		default:
			digest := fields[0]
			name := strings.TrimPrefix(fields[len(fields)-1], "*")
			if !isHexString(digest) {
				continue
			}
			if name == filename || pathBase(name) == filename {
				return strings.ToLower(digest)
			}
		}
	}
	return ""
}

func pathBase(name string) string {
	if idx := strings.LastIndexAny(name, "/\\"); idx >= 0 {
		return name[idx+1:]
	}
	return name
}

func checksumAlgoFor(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".md5"):
		return cache.AlgoMD5
	case strings.HasSuffix(lower, ".sha1"):
		return cache.AlgoSHA1
	default:
		return cache.AlgoSHA256
	}
}

func isHexString(value string) bool {
	if len(value) < 32 {
		return false
	}
	for _, r := range value {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}
