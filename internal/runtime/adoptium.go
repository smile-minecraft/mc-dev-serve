package runtime

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

// adoptiumAsset is the Temurin archive selected for a runtime spec.
type adoptiumAsset struct {
	URL      string
	Checksum string
	Version  string
	Filename string
}

// lookupAdoptium asks the Adoptium API v3 for the latest Temurin JRE that
// matches the required major version and target platform.
func (m *Manager) lookupAdoptium(ctx context.Context, spec Spec) (adoptiumAsset, error) {
	arch := adoptiumArch(spec.Arch)
	if arch == "" {
		return adoptiumAsset{}, fmt.Errorf("runtime: unsupported architecture %q", spec.Arch)
	}
	osName := adoptiumOS(spec.OS)
	if osName == "" {
		return adoptiumAsset{}, fmt.Errorf("runtime: unsupported operating system %q", spec.OS)
	}

	endpoint := fmt.Sprintf("%s/v3/assets/latest/%d/hotspot?architecture=%s&image_type=jre&os=%s&vendor=eclipse",
		strings.TrimRight(m.adoptiumBase, "/"), spec.Major, url.QueryEscape(arch), url.QueryEscape(osName))

	var payload []struct {
		Binary struct {
			Package struct {
				Checksum string `json:"checksum"`
				Link     string `json:"link"`
				Name     string `json:"name"`
				Size     int64  `json:"size"`
			} `json:"package"`
		} `json:"binary"`
		Release struct {
			Name    string `json:"name"`
			Semver  string `json:"semver"`
			Version struct {
				Major int `json:"major"`
			} `json:"version"`
		} `json:"release"`
	}
	if err := m.getJSON(ctx, endpoint, &payload); err != nil {
		return adoptiumAsset{}, err
	}

	for _, entry := range payload {
		pkg := entry.Binary.Package
		if pkg.Link == "" {
			continue
		}
		version := entry.Release.Semver
		if version == "" {
			version = entry.Release.Name
		}
		return adoptiumAsset{
			URL:      pkg.Link,
			Checksum: pkg.Checksum,
			Version:  version,
			Filename: pkg.Name,
		}, nil
	}
	return adoptiumAsset{}, fmt.Errorf("runtime: adoptium publishes no JRE %d for %s/%s", spec.Major, spec.OS, spec.Arch)
}

// fetchArchive downloads the Temurin archive into the cache directory and
// verifies its sha256 checksum. The staged file is removed on any failure.
func (m *Manager) fetchArchive(ctx context.Context, asset adoptiumAsset, dir string) (*cache.TempFile, error) {
	if asset.Checksum == "" {
		return nil, fmt.Errorf("runtime: %s publishes no sha256 checksum", asset.URL)
	}

	tmp, err := m.cache.CreateTemp(dir, ".runtime-*.tar.gz")
	if err != nil {
		return nil, err
	}

	resp, err := m.get(ctx, asset.URL)
	if err != nil {
		_ = tmp.Discard()
		return nil, err
	}
	defer resp.Body.Close()

	hasher, err := cache.NewHasher(cache.AlgoSHA256)
	if err != nil {
		_ = tmp.Discard()
		return nil, err
	}
	if _, err := io.Copy(io.MultiWriter(tmp, hasher), resp.Body); err != nil {
		_ = tmp.Discard()
		return nil, fmt.Errorf("runtime: download %s: %w", asset.URL, err)
	}

	actual := hex.EncodeToString(hasher.Sum(nil))
	if !cache.VerifyChecksum(asset.Checksum, actual) {
		_ = tmp.Discard()
		return nil, &ChecksumError{
			URL:      asset.URL,
			Expected: strings.ToLower(strings.TrimSpace(asset.Checksum)),
			Actual:   actual,
		}
	}
	return tmp, nil
}

// adoptiumArch maps Go architecture names onto Adoptium architecture names.
func adoptiumArch(goarch string) string {
	switch strings.ToLower(strings.TrimSpace(goarch)) {
	case "amd64":
		return "x64"
	case "arm64":
		return "aarch64"
	case "arm":
		return "arm"
	case "386":
		return "x86"
	case "ppc64le":
		return "ppc64le"
	case "s390x":
		return "s390x"
	case "riscv64":
		return "riscv64"
	default:
		return ""
	}
}

// adoptiumOS maps Go operating system names onto Adoptium operating system
// names.
func adoptiumOS(goos string) string {
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "linux":
		return "linux"
	case "darwin":
		return "mac"
	case "windows":
		return "windows"
	case "alpine":
		return "alpine-linux"
	default:
		return ""
	}
}
