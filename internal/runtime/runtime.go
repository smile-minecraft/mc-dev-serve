// Package runtime provisions the Java runtime a Minecraft version needs. It
// reuses a compatible system JRE when one is installed in the container and
// otherwise downloads the matching Temurin build into the shared cache, so one
// image can serve several Minecraft versions without bundling several JREs.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

const (
	// DefaultAdoptiumBase is the Adoptium API v3 endpoint.
	DefaultAdoptiumBase = "https://api.adoptium.net"
	// DefaultVendor is the JRE distribution used for on-demand downloads.
	DefaultVendor = "temurin"
	// DefaultUserAgent identifies this tool to the Adoptium API.
	DefaultUserAgent = "mc-dev-serve"
	// markerFileName records what a runtime directory holds.
	markerFileName = "marker.json"
)

// Sources reported by Runtime.Source.
const (
	SourceSystem   = "system"
	SourceCache    = "cache"
	SourceDownload = "download"
)

// Spec selects the Java runtime a caller needs.
type Spec struct {
	// Major is the required Java major version, for example 17 or 21.
	Major int
	// OS and Arch default to the local platform when empty.
	OS   string
	Arch string
}

// Normalize trims the spec and fills in the local platform.
func (s Spec) Normalize() Spec {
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

// Runtime describes a Java runtime that is ready to use.
type Runtime struct {
	JavaPath string
	Home     string
	Major    int
	Version  string
	// Source is one of SourceSystem, SourceCache or SourceDownload.
	Source string
}

// Options configures a Manager.
type Options struct {
	Cache     *cache.Manager
	Client    *http.Client
	Retry     RetryPolicy
	UserAgent string
	// AdoptiumBase overrides the Adoptium API endpoint.
	AdoptiumBase string
	// SystemJava replaces the built-in system JRE detection. It receives the
	// required major version and reports the java binary it found.
	SystemJava func(major int) (path string, found int, ok bool)
}

// Manager resolves and provisions Java runtimes.
type Manager struct {
	cache        *cache.Manager
	client       *http.Client
	retry        RetryPolicy
	userAgent    string
	adoptiumBase string
	systemJava   func(major int) (string, int, bool)
}

// New builds a Manager with defaults for every unset option.
func New(opts Options) (*Manager, error) {
	if opts.Cache == nil {
		return nil, errors.New("runtime: cache manager is required")
	}
	m := &Manager{
		cache:        opts.Cache,
		client:       opts.Client,
		retry:        opts.Retry.withDefaults(),
		userAgent:    opts.UserAgent,
		adoptiumBase: opts.AdoptiumBase,
		systemJava:   opts.SystemJava,
	}
	if m.client == nil {
		m.client = defaultHTTPClient()
	}
	if m.userAgent == "" {
		m.userAgent = DefaultUserAgent
	}
	if m.adoptiumBase == "" {
		m.adoptiumBase = DefaultAdoptiumBase
	}
	if m.systemJava == nil {
		m.systemJava = DetectSystemJava
	}
	return m, nil
}

// Ensure returns a usable Java runtime for spec. It prefers a compatible JRE
// already installed in the container, then a previously downloaded copy in the
// shared cache, and only downloads when neither is available.
func (m *Manager) Ensure(ctx context.Context, spec Spec) (Runtime, error) {
	spec = spec.Normalize()
	if spec.Major < MinMajor || spec.Major > MaxMajor {
		return Runtime{}, fmt.Errorf("runtime: unsupported java major version %d", spec.Major)
	}

	if m.systemJava != nil {
		if path, found, ok := m.systemJava(spec.Major); ok && path != "" && found >= spec.Major {
			return Runtime{
				JavaPath: path,
				Home:     filepath.Dir(filepath.Dir(path)),
				Major:    found,
				Source:   SourceSystem,
			}, nil
		}
	}

	name := runtimeDirName(spec)
	dir, err := m.cache.RuntimeDir(name)
	if err != nil {
		return Runtime{}, err
	}

	var out Runtime
	err = m.cache.Do(ctx, "runtime:"+name, func() error {
		if installed, ok := readMarker(dir, spec); ok {
			installed.Source = SourceCache
			out = installed
			return nil
		}
		installed, err := m.install(ctx, spec, dir)
		if err != nil {
			return err
		}
		out = installed
		return nil
	})
	if err != nil {
		return Runtime{}, err
	}
	return out, nil
}

// EnsureForMinecraft provisions the JRE a Minecraft version needs. A positive
// majorOverride replaces the built-in version mapping.
func (m *Manager) EnsureForMinecraft(ctx context.Context, mcVersion string, majorOverride int) (Runtime, error) {
	return m.Ensure(ctx, Spec{Major: ResolveMajor(mcVersion, majorOverride)})
}

// runtimeDirName builds the cache directory name for a runtime, for example
// "temurin-21-linux-amd64".
func runtimeDirName(spec Spec) string {
	return fmt.Sprintf("%s-%d-%s-%s", DefaultVendor, spec.Major, spec.OS, spec.Arch)
}

// marker records what was installed into a runtime directory.
type marker struct {
	Vendor  string `json:"vendor"`
	Major   int    `json:"major"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Version string `json:"version,omitempty"`
	// JavaPath is relative to the runtime directory so the cache stays
	// relocatable.
	JavaPath    string `json:"javaPath"`
	InstalledAt string `json:"installedAt,omitempty"`
}

// readMarker reports whether dir holds a complete runtime for spec.
func readMarker(dir string, spec Spec) (Runtime, bool) {
	data, err := os.ReadFile(filepath.Join(dir, markerFileName))
	if err != nil {
		return Runtime{}, false
	}
	var record marker
	if err := json.Unmarshal(data, &record); err != nil {
		return Runtime{}, false
	}
	if record.Major != spec.Major || record.OS != spec.OS || record.Arch != spec.Arch {
		return Runtime{}, false
	}
	if record.JavaPath == "" {
		return Runtime{}, false
	}
	javaPath := filepath.Join(dir, filepath.FromSlash(record.JavaPath))
	info, err := os.Stat(javaPath)
	if err != nil || info.IsDir() {
		return Runtime{}, false
	}
	return Runtime{
		JavaPath: javaPath,
		Home:     dir,
		Major:    record.Major,
		Version:  record.Version,
		Source:   SourceCache,
	}, true
}

// install downloads, verifies and unpacks a runtime into dir. The caller holds
// the runtime lock.
func (m *Manager) install(ctx context.Context, spec Spec, dir string) (Runtime, error) {
	asset, err := m.lookupAdoptium(ctx, spec)
	if err != nil {
		return Runtime{}, err
	}

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return Runtime{}, fmt.Errorf("runtime: prepare %s: %w", parent, err)
	}

	archive, err := m.fetchArchive(ctx, asset, parent)
	if err != nil {
		return Runtime{}, err
	}
	defer func() { _ = archive.Discard() }()

	staging, err := os.MkdirTemp(parent, ".staging-"+filepath.Base(dir)+"-")
	if err != nil {
		return Runtime{}, fmt.Errorf("runtime: create staging directory: %w", err)
	}
	cleaned := false
	defer func() {
		if !cleaned {
			_ = os.RemoveAll(staging)
		}
	}()

	if err := extractTarGz(archive.Path(), staging); err != nil {
		return Runtime{}, err
	}

	javaPath := filepath.Join(staging, "bin", "java")
	if info, err := os.Stat(javaPath); err != nil || info.IsDir() {
		return Runtime{}, fmt.Errorf("runtime: %s does not contain bin/java", asset.Filename)
	}

	record := marker{
		Vendor:      DefaultVendor,
		Major:       spec.Major,
		OS:          spec.OS,
		Arch:        spec.Arch,
		Version:     asset.Version,
		JavaPath:    "bin/java",
		InstalledAt: cache.Now(),
	}
	if err := writeJSONFile(filepath.Join(staging, markerFileName), record); err != nil {
		return Runtime{}, err
	}

	// Replacing the directory under the lock keeps concurrent callers from
	// observing a half-unpacked runtime.
	if err := os.RemoveAll(dir); err != nil {
		return Runtime{}, fmt.Errorf("runtime: clear %s: %w", dir, err)
	}
	if err := os.Rename(staging, dir); err != nil {
		return Runtime{}, fmt.Errorf("runtime: install %s: %w", dir, err)
	}
	cleaned = true

	return Runtime{
		JavaPath: filepath.Join(dir, "bin", "java"),
		Home:     dir,
		Major:    spec.Major,
		Version:  asset.Version,
		Source:   SourceDownload,
	}, nil
}

func writeJSONFile(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("runtime: encode %s: %w", path, err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("runtime: write %s: %w", path, err)
	}
	return nil
}
