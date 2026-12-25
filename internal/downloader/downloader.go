// Package downloader resolves official game core sources and downloads the
// matching artifact into the shared cache.
//
// Every supported source is resolved through its official API, verified against
// the checksum that API publishes, and stored with an atomic rename so that
// concurrent requests for the same core can never observe a partial file.
package downloader

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"runtime"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

// Supported core names.
const (
	CoreVanilla  = "vanilla"
	CorePaper    = "paper"
	CoreFolia    = "folia"
	CoreVelocity = "velocity"
	CorePurpur   = "purpur"
	CorePumpkin  = "pumpkin"
)

// Official endpoints used when no override is configured.
const (
	DefaultVanillaManifestURL = "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json"
	DefaultPaperV3Base        = "https://fill.papermc.io/v3"
	DefaultPaperV2Base        = "https://api.papermc.io/v2"
	DefaultPurpurBase         = "https://api.purpurmc.org/v2"
	DefaultGitHubAPIBase      = "https://api.github.com"
	DefaultPumpkinRepo        = "Pumpkin-MC/Pumpkin"
	DefaultUserAgent          = "mc-dev-serve"
)

// LatestVersion selects the newest version or build a source offers.
const LatestVersion = "latest"

// SupportedCores lists every core this package can resolve.
func SupportedCores() []string {
	return []string{CoreVanilla, CorePaper, CoreFolia, CoreVelocity, CorePurpur, CorePumpkin}
}

// CoreSpec identifies the core artifact a caller wants.
type CoreSpec struct {
	Core    string
	Version string
	Build   string
	// OS and Arch describe the target container. They default to the runtime
	// platform and only matter for cores published per platform (pumpkin).
	OS   string
	Arch string
}

// Normalize lowercases and trims the spec and fills in the local platform.
func (s CoreSpec) Normalize() CoreSpec {
	s.Core = strings.ToLower(strings.TrimSpace(s.Core))
	s.Version = strings.TrimSpace(s.Version)
	s.Build = strings.TrimSpace(s.Build)
	s.OS = strings.ToLower(strings.TrimSpace(s.OS))
	s.Arch = strings.ToLower(strings.TrimSpace(s.Arch))
	if s.OS == "" {
		s.OS = runtime.GOOS
	}
	if s.Arch == "" {
		s.Arch = runtime.GOARCH
	}
	return s
}

// Validate reports whether the spec names a supported core and safe path
// components.
func (s CoreSpec) Validate() error {
	switch s.Core {
	case CoreVanilla, CorePaper, CoreFolia, CoreVelocity, CorePurpur, CorePumpkin:
	case "":
		return errors.New("downloader: core is required")
	default:
		return fmt.Errorf("downloader: unsupported core %q (supported: %s)", s.Core, strings.Join(SupportedCores(), ", "))
	}
	if s.Version != "" {
		if err := cache.CheckComponent("version", s.Version); err != nil {
			return err
		}
	}
	if s.Build != "" {
		if err := cache.CheckComponent("build", s.Build); err != nil {
			return err
		}
	}
	return nil
}

// ResolvedArtifact is a concrete download location published by a source.
type ResolvedArtifact struct {
	Core       string
	Version    string
	Build      string
	URL        string
	Filename   string
	Checksum   string
	HashAlgo   string
	Executable bool
	// OS and Arch are only set for artifacts published per platform. They stay
	// empty for portable JVM archives so one download serves every platform.
	OS   string
	Arch string
}

// Fetched describes an artifact that is present in the shared cache.
type Fetched struct {
	Path     string
	Artifact ResolvedArtifact
	Metadata cache.Metadata
	// CacheHit reports that no download happened during this call.
	CacheHit bool
}

// ChecksumError reports that a downloaded file disagreed with the checksum the
// source published. The staged bytes are discarded and never cached.
type ChecksumError struct {
	URL      string
	Algo     string
	Expected string
	Actual   string
}

func (e *ChecksumError) Error() string {
	return fmt.Sprintf("downloader: checksum mismatch for %s (%s): expected %s, got %s", e.URL, e.Algo, e.Expected, e.Actual)
}

// Options configures a Downloader. Source endpoints are injectable so tests can
// point them at an httptest server.
type Options struct {
	Cache     *cache.Manager
	Client    *http.Client
	Retry     RetryPolicy
	UserAgent string

	VanillaManifestURL string
	PaperV3Base        string
	PaperV2Base        string
	PurpurBase         string
	GitHubAPIBase      string
	PumpkinRepo        string
}

// Downloader resolves and downloads cores into a shared cache.
type Downloader struct {
	cache     *cache.Manager
	client    *http.Client
	retry     RetryPolicy
	userAgent string

	vanillaManifestURL string
	paperV3Base        string
	paperV2Base        string
	purpurBase         string
	githubAPIBase      string
	pumpkinRepo        string
}

// New builds a Downloader with defaults for every unset option.
func New(opts Options) (*Downloader, error) {
	if opts.Cache == nil {
		return nil, errors.New("downloader: cache manager is required")
	}
	d := &Downloader{
		cache:              opts.Cache,
		client:             opts.Client,
		retry:              opts.Retry.WithDefaults(),
		userAgent:          opts.UserAgent,
		vanillaManifestURL: opts.VanillaManifestURL,
		paperV3Base:        opts.PaperV3Base,
		paperV2Base:        opts.PaperV2Base,
		purpurBase:         opts.PurpurBase,
		githubAPIBase:      opts.GitHubAPIBase,
		pumpkinRepo:        opts.PumpkinRepo,
	}
	if d.client == nil {
		d.client = defaultHTTPClient()
	}
	if d.userAgent == "" {
		d.userAgent = DefaultUserAgent
	}
	if d.vanillaManifestURL == "" {
		d.vanillaManifestURL = DefaultVanillaManifestURL
	}
	if d.paperV3Base == "" {
		d.paperV3Base = DefaultPaperV3Base
	}
	if d.paperV2Base == "" {
		d.paperV2Base = DefaultPaperV2Base
	}
	if d.purpurBase == "" {
		d.purpurBase = DefaultPurpurBase
	}
	if d.githubAPIBase == "" {
		d.githubAPIBase = DefaultGitHubAPIBase
	}
	if d.pumpkinRepo == "" {
		d.pumpkinRepo = DefaultPumpkinRepo
	}
	return d, nil
}

// FetchCore returns the cached path of the requested core, downloading it only
// when the cache cannot satisfy the request. Concurrent calls for the same spec
// share one download: the first caller fetches and the others wait for the lock
// and then observe a cache hit.
func (d *Downloader) FetchCore(ctx context.Context, spec CoreSpec) (Fetched, error) {
	spec = spec.Normalize()
	if err := spec.Validate(); err != nil {
		return Fetched{}, err
	}

	key := fmt.Sprintf("core:%s:%s:%s:%s:%s", spec.Core, spec.Version, spec.Build, spec.OS, spec.Arch)
	var out Fetched
	err := d.cache.Do(ctx, key, func() error {
		if hasConcreteVersion(spec.Version) {
			meta, artifactPath, err := d.lookup(spec, spec.Version, concreteBuild(spec.Build))
			if err == nil {
				out = Fetched{Path: artifactPath, Artifact: artifactFromMetadata(meta), Metadata: meta, CacheHit: true}
				return nil
			}
			if !errors.Is(err, cache.ErrCacheMiss) {
				return err
			}
		}

		artifact, err := d.resolve(ctx, spec)
		if err != nil {
			return err
		}
		if meta, artifactPath, err := d.lookup(spec, artifact.Version, artifact.Build); err == nil {
			out = Fetched{Path: artifactPath, Artifact: artifact, Metadata: meta, CacheHit: true}
			return nil
		} else if !errors.Is(err, cache.ErrCacheMiss) {
			return err
		}

		meta, artifactPath, err := d.store(ctx, artifact)
		if err != nil {
			return err
		}
		out = Fetched{Path: artifactPath, Artifact: artifact, Metadata: meta}
		return nil
	})
	if err != nil {
		return Fetched{}, err
	}
	return out, nil
}

// ProvisionResult pairs a cached core with the instance-local path it was
// linked to.
type ProvisionResult struct {
	Fetched
	LinkedPath string
}

// Provision makes the requested core available inside an instance directory
// without copying it: the cached file is hardlinked when dst lives on the same
// filesystem as the cache volume and symlinked when it does not.
func (d *Downloader) Provision(ctx context.Context, spec CoreSpec, dst string) (ProvisionResult, error) {
	if strings.TrimSpace(dst) == "" {
		return ProvisionResult{}, errors.New("downloader: provision destination is required")
	}
	fetched, err := d.FetchCore(ctx, spec)
	if err != nil {
		return ProvisionResult{}, err
	}
	if err := cache.LinkOrSymlink(fetched.Path, dst); err != nil {
		return ProvisionResult{}, err
	}
	return ProvisionResult{Fetched: fetched, LinkedPath: dst}, nil
}

// Resolve resolves the download location of a spec without downloading it.
func (d *Downloader) Resolve(ctx context.Context, spec CoreSpec) (ResolvedArtifact, error) {
	spec = spec.Normalize()
	if err := spec.Validate(); err != nil {
		return ResolvedArtifact{}, err
	}
	return d.resolve(ctx, spec)
}

func (d *Downloader) resolve(ctx context.Context, spec CoreSpec) (ResolvedArtifact, error) {
	switch spec.Core {
	case CoreVanilla:
		return d.resolveVanilla(ctx, spec)
	case CorePaper, CoreFolia, CoreVelocity:
		return d.resolvePaperMC(ctx, spec)
	case CorePurpur:
		return d.resolvePurpur(ctx, spec)
	case CorePumpkin:
		return d.resolvePumpkin(ctx, spec)
	default:
		return ResolvedArtifact{}, fmt.Errorf("downloader: unsupported core %q", spec.Core)
	}
}

// lookup finds a cached artifact for spec. An empty build matches any build.
func (d *Downloader) lookup(spec CoreSpec, version, build string) (cache.Metadata, string, error) {
	return d.cache.Lookup(spec.Core, version, func(meta cache.Metadata) bool {
		if meta.Core != "" && meta.Core != spec.Core {
			return false
		}
		if build != "" && meta.Build != build {
			return false
		}
		// Platform-specific artifacts must match the requested platform, while
		// portable JVM archives are shared across platforms.
		if meta.OS != "" && meta.OS != spec.OS {
			return false
		}
		if meta.Arch != "" && meta.Arch != spec.Arch {
			return false
		}
		return true
	})
}

// store downloads artifact into the cache, verifies its checksum and records
// the metadata. On any failure the staged bytes are removed.
func (d *Downloader) store(ctx context.Context, artifact ResolvedArtifact) (cache.Metadata, string, error) {
	if artifact.URL == "" {
		return cache.Metadata{}, "", fmt.Errorf("downloader: %s %s resolved without a download URL", artifact.Core, artifact.Version)
	}
	if artifact.Filename == "" {
		return cache.Metadata{}, "", fmt.Errorf("downloader: %s %s resolved without a filename", artifact.Core, artifact.Version)
	}
	if artifact.Checksum != "" && artifact.HashAlgo == "" {
		return cache.Metadata{}, "", fmt.Errorf("downloader: %s %s published a checksum without an algorithm", artifact.Core, artifact.Version)
	}

	dir, err := d.cache.CoreVersionDir(artifact.Core, artifact.Version)
	if err != nil {
		return cache.Metadata{}, "", err
	}
	tmp, err := d.cache.CreateTemp(dir, ".download-*")
	if err != nil {
		return cache.Metadata{}, "", err
	}
	defer func() { _ = tmp.Discard() }()

	resp, err := d.get(ctx, artifact.URL)
	if err != nil {
		return cache.Metadata{}, "", err
	}
	defer resp.Body.Close()

	var hasher interface {
		Write([]byte) (int, error)
		Sum([]byte) []byte
	}
	var writer io.Writer = tmp
	if artifact.Checksum != "" {
		h, err := cache.NewHasher(artifact.HashAlgo)
		if err != nil {
			return cache.Metadata{}, "", err
		}
		hasher = h
		writer = io.MultiWriter(tmp, h)
	}

	size, err := io.Copy(writer, resp.Body)
	if err != nil {
		return cache.Metadata{}, "", fmt.Errorf("downloader: download %s: %w", artifact.URL, err)
	}

	if hasher != nil {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if !cache.VerifyChecksum(artifact.Checksum, actual) {
			return cache.Metadata{}, "", &ChecksumError{
				URL:      artifact.URL,
				Algo:     cache.NormalizeAlgo(artifact.HashAlgo),
				Expected: strings.ToLower(strings.TrimSpace(artifact.Checksum)),
				Actual:   actual,
			}
		}
	}

	if artifact.Executable {
		if err := tmp.Chmod(0o755); err != nil {
			return cache.Metadata{}, "", err
		}
	}

	meta := cache.Metadata{
		Core:       artifact.Core,
		Version:    artifact.Version,
		Build:      artifact.Build,
		Filename:   artifact.Filename,
		URL:        artifact.URL,
		Checksum:   strings.ToLower(strings.TrimSpace(artifact.Checksum)),
		HashAlgo:   cache.NormalizeAlgo(artifact.HashAlgo),
		OS:         artifact.OS,
		Arch:       artifact.Arch,
		Size:       size,
		Executable: artifact.Executable,
		FetchedAt:  cache.Now(),
	}
	artifactPath, err := d.cache.StoreArtifact(dir, meta, tmp)
	if err != nil {
		return cache.Metadata{}, "", err
	}
	return meta, artifactPath, nil
}

func artifactFromMetadata(meta cache.Metadata) ResolvedArtifact {
	return ResolvedArtifact{
		Core:       meta.Core,
		Version:    meta.Version,
		Build:      meta.Build,
		URL:        meta.URL,
		Filename:   meta.Filename,
		Checksum:   meta.Checksum,
		HashAlgo:   meta.HashAlgo,
		Executable: meta.Executable,
		OS:         meta.OS,
		Arch:       meta.Arch,
	}
}

func isLatest(value string) bool {
	trimmed := strings.TrimSpace(value)
	return trimmed == "" || strings.EqualFold(trimmed, LatestVersion)
}

func hasConcreteVersion(version string) bool {
	if isLatest(version) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(version)) {
	case "snapshot", "release":
		return false
	default:
		return true
	}
}

func concreteBuild(build string) string {
	if isLatest(build) {
		return ""
	}
	return build
}

// filenameFromURL derives a download filename from a URL, falling back to the
// provided default when the URL has no usable basename.
func filenameFromURL(rawURL, fallback string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fallback
	}
	base := path.Base(parsed.Path)
	if base == "" || base == "." || base == "/" {
		return fallback
	}
	if err := cache.CheckComponent("filename", base); err != nil {
		return fallback
	}
	return base
}

func versionLabel(version string) string {
	if isLatest(version) {
		return LatestVersion
	}
	return version
}
