// Package packhost loads the resource pack manifests mc-asset emits, verifies
// the SHA-1 of the pack archive and serves the registered packs over a small
// instance-scoped HTTP handler, so a Daemon can host test resource packs for
// its instances without any third-party dependency.
package packhost

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// RoutePrefix is the HTTP path prefix the host serves its packs below.
const RoutePrefix = "/packs/"

// ManifestFileName is the manifest file mc-asset writes next to a pack archive.
const ManifestFileName = "manifest.json"

// PackageFormatZip is the only archive format the host serves.
const PackageFormatZip = "zip"

const sha1HexLength = 40

// Errors reported by the manifest and pack loaders.
var (
	// ErrInvalidManifest reports a manifest.json the host cannot trust.
	ErrInvalidManifest = errors.New("packhost: invalid manifest")
	// ErrSHA1Mismatch reports an archive whose SHA-1 differs from the manifest.
	ErrSHA1Mismatch = errors.New("packhost: sha1 mismatch")
	// ErrPackNotFound reports an unknown pack route.
	ErrPackNotFound = errors.New("packhost: pack not found")
	// ErrInvalidPack reports a register call with unusable arguments.
	ErrInvalidPack = errors.New("packhost: invalid pack")
)

// Manifest is the normalized resource-pack descriptor emitted by mc-asset.
// The archive path is accepted under three spellings: zip, packPath and file.
type Manifest struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Format  string `json:"format,omitempty"`
	// Zip, PackPath and File all carry the archive path, relative to the
	// manifest directory or absolute.
	Zip      string `json:"zip,omitempty"`
	PackPath string `json:"packPath,omitempty"`
	File     string `json:"file,omitempty"`
	SHA1     string `json:"sha1,omitempty"`
	Size     int64  `json:"size,omitempty"`

	// ManifestPath is the absolute path the manifest was read from.
	ManifestPath string `json:"-"`
	// ArchivePath is the absolute path of the verified archive.
	ArchivePath string `json:"-"`
}

// archiveRef returns the archive path the manifest points at under any of the
// accepted spellings.
func (m Manifest) archiveRef() string {
	for _, ref := range []string{m.Zip, m.PackPath, m.File} {
		if trimmed := strings.TrimSpace(ref); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// Pack is one verified resource pack archive ready to be hosted. Manifest is
// zero when the pack was loaded from a bare .zip path.
type Pack struct {
	Manifest Manifest

	// Filename is the base name of the archive.
	Filename string
	// Path is the absolute archive path, empty when the pack came from bytes.
	Path string
	// SHA1 is the lowercase hex SHA-1 measured over Data.
	SHA1 string
	// Size is the archive length in bytes.
	Size int64
	// Data is the verified archive.
	Data []byte
}

// Name returns the pack name the manifest recorded, if any.
func (p Pack) Name() string { return p.Manifest.Name }

// Version returns the pack version the manifest recorded, if any.
func (p Pack) Version() string { return p.Manifest.Version }

// NormalizeSHA1 validates a hex SHA-1 and returns it lowercase.
func NormalizeSHA1(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if len(trimmed) != sha1HexLength {
		return "", fmt.Errorf("%w: sha1 %q must be %d hex characters", ErrInvalidManifest, value, sha1HexLength)
	}
	decoded, err := hex.DecodeString(trimmed)
	if err != nil || len(decoded) != sha1HexLength/2 {
		return "", fmt.Errorf("%w: sha1 %q is not hexadecimal", ErrInvalidManifest, value)
	}
	return strings.ToLower(trimmed), nil
}

// HashBytes returns the lowercase hex SHA-1 of data.
func HashBytes(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}

// LoadManifest reads one mc-asset manifest.json, resolves the archive path and
// verifies that the archive exists and hashes to the sha1 the manifest
// records. A mismatch reports both the expected and the actual digest.
func LoadManifest(path string) (Manifest, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return Manifest{}, fmt.Errorf("%w: manifest path is required", ErrInvalidManifest)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return Manifest{}, fmt.Errorf("packhost: resolve %q: %w", path, err)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return Manifest{}, fmt.Errorf("packhost: read manifest %s: %w", abs, err)
	}
	var manifest Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: parse %s: %v", ErrInvalidManifest, abs, err)
	}
	manifest.ManifestPath = abs

	ref := manifest.archiveRef()
	if ref == "" {
		return Manifest{}, fmt.Errorf("%w: %s does not name a zip, packPath or file", ErrInvalidManifest, abs)
	}
	archive := ref
	if !filepath.IsAbs(archive) {
		archive = filepath.Join(filepath.Dir(abs), filepath.FromSlash(ref))
	}
	archive = filepath.Clean(archive)
	if filepath.Ext(strings.ToLower(archive)) != "."+PackageFormatZip {
		return Manifest{}, fmt.Errorf("%w: archive %s is not a .zip", ErrInvalidManifest, archive)
	}

	expected, err := NormalizeSHA1(manifest.SHA1)
	if err != nil {
		return Manifest{}, err
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		return Manifest{}, fmt.Errorf("packhost: read pack archive %s: %w", archive, err)
	}
	if len(data) == 0 {
		return Manifest{}, fmt.Errorf("%w: pack archive %s is empty", ErrInvalidManifest, archive)
	}
	actual := HashBytes(data)
	if actual != expected {
		return Manifest{}, fmt.Errorf("%w: %s expected sha1 %s but the archive hashes to %s",
			ErrSHA1Mismatch, archive, expected, actual)
	}

	manifest.SHA1 = expected
	manifest.ArchivePath = archive
	if manifest.Size <= 0 {
		manifest.Size = int64(len(data))
	}
	return manifest, nil
}

// LoadPack loads a resource pack from either an mc-asset manifest.json (the
// manifest is parsed and the archive SHA-1 is verified against it) or a bare
// .zip archive (the archive is read and hashed directly).
func LoadPack(path string) (Pack, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return Pack{}, fmt.Errorf("%w: pack path is required", ErrInvalidPack)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return Pack{}, fmt.Errorf("packhost: resolve %q: %w", path, err)
	}
	switch strings.ToLower(filepath.Ext(abs)) {
	case ".json":
		manifest, err := LoadManifest(abs)
		if err != nil {
			return Pack{}, err
		}
		data, err := os.ReadFile(manifest.ArchivePath)
		if err != nil {
			return Pack{}, fmt.Errorf("packhost: read pack archive %s: %w", manifest.ArchivePath, err)
		}
		return Pack{
			Manifest: manifest,
			Filename: filepath.Base(manifest.ArchivePath),
			Path:     manifest.ArchivePath,
			SHA1:     manifest.SHA1,
			Size:     int64(len(data)),
			Data:     data,
		}, nil
	case "." + PackageFormatZip:
		data, err := os.ReadFile(abs)
		if err != nil {
			return Pack{}, fmt.Errorf("packhost: read pack archive %s: %w", abs, err)
		}
		if len(data) == 0 {
			return Pack{}, fmt.Errorf("%w: pack archive %s is empty", ErrInvalidPack, abs)
		}
		return Pack{
			Filename: filepath.Base(abs),
			Path:     abs,
			SHA1:     HashBytes(data),
			Size:     int64(len(data)),
			Data:     data,
		}, nil
	default:
		return Pack{}, fmt.Errorf("%w: %s is neither a manifest.json nor a .zip archive", ErrInvalidPack, abs)
	}
}

// HostedPack describes one resource pack a Host serves for one instance.
type HostedPack struct {
	InstanceID string `json:"instanceId"`
	Filename   string `json:"filename"`
	SHA1       string `json:"sha1"`
	Size       int    `json:"size"`
	URL        string `json:"url"`
}

// entry is one registered pack plus the bytes served for it.
type entry struct {
	pack HostedPack
	data []byte
	etag string
}

// Host serves resource packs over HTTP, scoped by instance id so two instances
// of the same daemon can host different pack versions side by side. Every
// method is safe for concurrent use.
type Host struct {
	mu      sync.RWMutex
	baseURL string
	entries map[string]*entry
}

// NewHost builds a host that renders pack URLs below baseURL. An empty base
// URL yields path-only URLs until SetBaseURL is called.
func NewHost(baseURL string) *Host {
	return &Host{
		baseURL: normalizeBaseURL(baseURL),
		entries: make(map[string]*entry),
	}
}

// normalizeBaseURL trims trailing slashes off a base URL.
func normalizeBaseURL(baseURL string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/")
}

// SetBaseURL rewrites the base URL every later pack URL is rendered under.
func (h *Host) SetBaseURL(baseURL string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.baseURL = normalizeBaseURL(baseURL)
}

// BaseURL returns the base URL pack URLs are rendered under.
func (h *Host) BaseURL() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.baseURL
}

// Path returns the instance-scoped route of one pack, for example
// /packs/paper-1/<sha1>.zip.
func Path(instanceID, sha1 string) string {
	return RoutePrefix + instanceID + "/" + sha1 + "." + PackageFormatZip
}

// Register validates data against expectedSHA1 (when one is given), stores the
// pack under instanceID and returns the hosted descriptor. Registering a new
// pack for the same instance replaces the previous one without touching any
// other instance.
func (h *Host) Register(instanceID, filename string, data []byte, expectedSHA1 string) (HostedPack, error) {
	id, err := normalizeInstanceID(instanceID)
	if err != nil {
		return HostedPack{}, err
	}
	if len(data) == 0 {
		return HostedPack{}, fmt.Errorf("%w: pack archive is empty", ErrInvalidPack)
	}
	actual := HashBytes(data)
	if trimmed := strings.TrimSpace(expectedSHA1); trimmed != "" {
		expected, err := NormalizeSHA1(trimmed)
		if err != nil {
			return HostedPack{}, fmt.Errorf("%w: %v", ErrInvalidPack, err)
		}
		if actual != expected {
			return HostedPack{}, fmt.Errorf("%w: expected sha1 %s but the archive hashes to %s",
				ErrSHA1Mismatch, expected, actual)
		}
	}
	name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = actual + "." + PackageFormatZip
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	pack := HostedPack{
		InstanceID: id,
		Filename:   name,
		SHA1:       actual,
		Size:       len(data),
		URL:        h.baseURL + Path(id, actual),
	}
	h.entries[id] = &entry{
		pack: pack,
		data: append([]byte(nil), data...),
		etag: "\"" + actual + "\"",
	}
	return pack, nil
}

// Unregister drops the pack of one instance. Removing an unknown instance is a
// no-op, so a stop or delete cleanup can call it unconditionally.
func (h *Host) Unregister(instanceID string) {
	key := strings.ToLower(strings.TrimSpace(instanceID))
	if key == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.entries, key)
}

// Get returns the pack currently hosted for one instance.
func (h *Host) Get(instanceID string) (HostedPack, bool) {
	key := strings.ToLower(strings.TrimSpace(instanceID))
	h.mu.RLock()
	defer h.mu.RUnlock()
	e, ok := h.entries[key]
	if !ok {
		return HostedPack{}, false
	}
	return e.pack, true
}

// Len returns how many instances currently host a pack.
func (h *Host) Len() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.entries)
}

// normalizeInstanceID validates an instance id used in a pack route.
func normalizeInstanceID(instanceID string) (string, error) {
	key := strings.ToLower(strings.TrimSpace(instanceID))
	if key == "" {
		return "", fmt.Errorf("%w: instance id is required", ErrInvalidPack)
	}
	if strings.ContainsAny(key, "/\\?#%") || strings.Contains(key, "..") {
		return "", fmt.Errorf("%w: invalid instance id %q", ErrInvalidPack, instanceID)
	}
	return key, nil
}

// ServeHTTP serves GET and HEAD for /packs/<instance_id>/<sha1>.zip.
func (h *Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	instanceID, sha1, ok := parsePackRoute(r.URL.Path)
	if !ok {
		http.Error(w, "pack not found", http.StatusNotFound)
		return
	}
	h.mu.RLock()
	e, found := h.entries[instanceID]
	h.mu.RUnlock()
	if !found || e.pack.SHA1 != sha1 {
		http.Error(w, "pack not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("ETag", e.etag)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(e.data)))
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match != "" && match == e.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(e.data)
}

// parsePackRoute splits /packs/<instance_id>/<sha1>.zip into its parts.
func parsePackRoute(path string) (string, string, bool) {
	if !strings.HasPrefix(path, RoutePrefix) {
		return "", "", false
	}
	rest := strings.Trim(strings.TrimPrefix(path, RoutePrefix), "/")
	segments := strings.Split(rest, "/")
	if len(segments) != 2 {
		return "", "", false
	}
	instanceID, err := normalizeInstanceID(segments[0])
	if err != nil {
		return "", "", false
	}
	file := segments[1]
	ext := filepath.Ext(file)
	if strings.ToLower(ext) != "."+PackageFormatZip || len(ext) >= len(file) {
		return "", "", false
	}
	digest, err := NormalizeSHA1(file[:len(file)-len(ext)])
	if err != nil {
		return "", "", false
	}
	return instanceID, digest, true
}

// SortedInstances lists the instance ids that currently host a pack.
func (h *Host) SortedInstances() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]string, 0, len(h.entries))
	for id := range h.entries {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
