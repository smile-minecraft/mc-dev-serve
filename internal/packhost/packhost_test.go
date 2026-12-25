package packhost

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// writePack writes a pack archive plus the manifest.json mc-asset would emit
// for it and returns the manifest path and the archive digest.
func writePack(t *testing.T, dir, archiveName string, data []byte) (string, string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	archivePath := filepath.Join(dir, archiveName)
	if err := os.WriteFile(archivePath, data, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	manifest := map[string]any{
		"name":    "BloodCraft Test Pack",
		"version": "1.0.0",
		"format":  "zip",
		"zip":     archiveName,
		"sha1":    HashBytes(data),
		"size":    len(data),
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	manifestPath := filepath.Join(dir, ManifestFileName)
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return manifestPath, HashBytes(data)
}

func TestLoadManifestRelativeArchivePath(t *testing.T) {
	dir := t.TempDir()
	data := []byte("PK\x03\x04relative-pack")
	manifestPath, digest := writePack(t, filepath.Join(dir, "pack"), "pack.zip", data)

	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if manifest.SHA1 != digest {
		t.Fatalf("manifest sha1 = %s, want %s", manifest.SHA1, digest)
	}
	if manifest.Name != "BloodCraft Test Pack" || manifest.Version != "1.0.0" {
		t.Fatalf("manifest metadata = %+v", manifest)
	}
	wantArchive := filepath.Join(filepath.Dir(manifestPath), "pack.zip")
	if manifest.ArchivePath != wantArchive {
		t.Fatalf("archive path = %s, want %s", manifest.ArchivePath, wantArchive)
	}
	if manifest.Size != int64(len(data)) {
		t.Fatalf("manifest size = %d, want %d", manifest.Size, len(data))
	}
}

func TestLoadManifestAbsoluteArchivePathAndAliases(t *testing.T) {
	dir := t.TempDir()
	data := []byte("PK\x03\x04absolute-pack")
	archive := filepath.Join(dir, "elsewhere", "pack.zip")
	if err := os.MkdirAll(filepath.Dir(archive), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(archive, data, 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	digest := HashBytes(data)

	for _, field := range []string{"zip", "packPath", "file"} {
		t.Run(field, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{field: archive, "sha1": strings.ToUpper(digest), "version": "2.0.0"})
			if err != nil {
				t.Fatalf("encode manifest: %v", err)
			}
			manifestPath := filepath.Join(t.TempDir(), ManifestFileName)
			if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
				t.Fatalf("write manifest: %v", err)
			}
			manifest, err := LoadManifest(manifestPath)
			if err != nil {
				t.Fatalf("LoadManifest(%s): %v", field, err)
			}
			if manifest.SHA1 != digest {
				t.Fatalf("sha1 = %s, want the lowercase digest %s", manifest.SHA1, digest)
			}
			if manifest.ArchivePath != archive {
				t.Fatalf("archive path = %s, want %s", manifest.ArchivePath, archive)
			}
		})
	}
}

func TestLoadManifestRejectsTamperedArchive(t *testing.T) {
	dir := t.TempDir()
	manifestPath, digest := writePack(t, dir, "pack.zip", []byte("PK\x03\x04original"))

	// Tamper with the archive after the manifest was written.
	if err := os.WriteFile(filepath.Join(dir, "pack.zip"), []byte("PK\x03\x04tampered"), 0o644); err != nil {
		t.Fatalf("rewrite archive: %v", err)
	}

	_, err := LoadManifest(manifestPath)
	if err == nil {
		t.Fatal("LoadManifest accepted a tampered archive")
	}
	if !errors.Is(err, ErrSHA1Mismatch) {
		t.Fatalf("error = %v, want ErrSHA1Mismatch", err)
	}
	message := err.Error()
	if !strings.Contains(message, digest) {
		t.Fatalf("error %q does not report the expected sha1 %s", message, digest)
	}
	if !strings.Contains(message, HashBytes([]byte("PK\x03\x04tampered"))) {
		t.Fatalf("error %q does not report the actual sha1", message)
	}
}

func TestLoadManifestRejectsInvalidSHA1(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pack.zip"), []byte("PK\x03\x04"), 0o644); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	for _, value := range []string{"", "not-a-sha1", "abc123", strings.Repeat("z", 40)} {
		raw, err := json.Marshal(map[string]any{"zip": "pack.zip", "sha1": value})
		if err != nil {
			t.Fatalf("encode manifest: %v", err)
		}
		manifestPath := filepath.Join(t.TempDir(), ManifestFileName)
		if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
		if _, err := LoadManifest(manifestPath); err == nil || !errors.Is(err, ErrInvalidManifest) {
			t.Fatalf("LoadManifest accepted sha1 %q: %v", value, err)
		}
	}
}

func TestLoadManifestRequiresArchive(t *testing.T) {
	dir := t.TempDir()
	raw, err := json.Marshal(map[string]any{"sha1": strings.Repeat("a", 40)})
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	manifestPath := filepath.Join(dir, ManifestFileName)
	if err := os.WriteFile(manifestPath, raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if _, err := LoadManifest(manifestPath); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("LoadManifest error = %v, want ErrInvalidManifest", err)
	}
}

func TestLoadPackFromManifestAndZip(t *testing.T) {
	dir := t.TempDir()
	data := []byte("PK\x03\x04loadpack")
	manifestPath, digest := writePack(t, dir, "pack.zip", data)

	fromManifest, err := LoadPack(manifestPath)
	if err != nil {
		t.Fatalf("LoadPack(manifest): %v", err)
	}
	if fromManifest.SHA1 != digest || string(fromManifest.Data) != string(data) {
		t.Fatalf("pack from manifest = %+v", fromManifest)
	}
	if fromManifest.Filename != "pack.zip" || fromManifest.Version() != "1.0.0" {
		t.Fatalf("pack metadata = filename %q version %q", fromManifest.Filename, fromManifest.Version())
	}

	fromZip, err := LoadPack(filepath.Join(dir, "pack.zip"))
	if err != nil {
		t.Fatalf("LoadPack(zip): %v", err)
	}
	if fromZip.SHA1 != digest || string(fromZip.Data) != string(data) {
		t.Fatalf("pack from zip = %+v", fromZip)
	}
	if fromZip.Version() != "" {
		t.Fatalf("bare zip version = %q, want empty", fromZip.Version())
	}

	if _, err := LoadPack(filepath.Join(dir, "notes.txt")); !errors.Is(err, ErrInvalidPack) {
		t.Fatalf("LoadPack(notes.txt) error = %v, want ErrInvalidPack", err)
	}
}

func TestRegisterValidatesSHA1(t *testing.T) {
	host := NewHost("http://127.0.0.1:7777")
	data := []byte("PK\x03\x04hosted")
	digest := HashBytes(data)

	hosted, err := host.Register("paper-1", "pack.zip", data, strings.ToUpper(digest))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if hosted.SHA1 != digest || hosted.Size != len(data) || hosted.URL != "http://127.0.0.1:7777/packs/paper-1/"+digest+".zip" {
		t.Fatalf("hosted pack = %+v", hosted)
	}

	if _, err := host.Register("paper-1", "pack.zip", data, strings.Repeat("0", 40)); !errors.Is(err, ErrSHA1Mismatch) {
		t.Fatalf("Register with wrong sha1 error = %v, want ErrSHA1Mismatch", err)
	}
	if _, err := host.Register("", "pack.zip", data, ""); !errors.Is(err, ErrInvalidPack) {
		t.Fatalf("Register without instance error = %v, want ErrInvalidPack", err)
	}
	if _, err := host.Register("../escape", "pack.zip", data, ""); !errors.Is(err, ErrInvalidPack) {
		t.Fatalf("Register with escaping id error = %v, want ErrInvalidPack", err)
	}
	if len(host.SortedInstances()) != 1 {
		t.Fatalf("hosted instances = %v, want only paper-1", host.SortedInstances())
	}
}

func TestHostServesMultipleInstancesSideBySide(t *testing.T) {
	host := NewHost("http://127.0.0.1:7777")
	v1 := []byte("PK\x03\x04pack-v1")
	v2 := []byte("PK\x03\x04pack-v2")

	first, err := host.Register("paper-v1", "pack.zip", v1, HashBytes(v1))
	if err != nil {
		t.Fatalf("register paper-v1: %v", err)
	}
	second, err := host.Register("paper-v2", "pack.zip", v2, HashBytes(v2))
	if err != nil {
		t.Fatalf("register paper-v2: %v", err)
	}
	if first.URL == second.URL {
		t.Fatalf("both instances share the URL %s", first.URL)
	}
	if got := host.SortedInstances(); len(got) != 2 || got[0] != "paper-v1" || got[1] != "paper-v2" {
		t.Fatalf("hosted instances = %v", got)
	}

	for _, tc := range []struct {
		instance string
		data     []byte
	}{{"paper-v1", v1}, {"paper-v2", v2}} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, Path(tc.instance, HashBytes(tc.data)), nil)
		host.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", tc.instance, recorder.Code)
		}
		if body := recorder.Body.Bytes(); string(body) != string(tc.data) {
			t.Fatalf("%s: body = %q, want %q", tc.instance, body, tc.data)
		}
		header := recorder.Header()
		if got := header.Get("Content-Type"); got != "application/zip" {
			t.Fatalf("%s: content type = %q", tc.instance, got)
		}
		if got, want := header.Get("ETag"), "\""+HashBytes(tc.data)+"\""; got != want {
			t.Fatalf("%s: etag = %q, want %q", tc.instance, got, want)
		}
		if got := header.Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("%s: cache control = %q", tc.instance, got)
		}
	}
}

func TestHostHeadAndNotFound(t *testing.T) {
	host := NewHost("http://127.0.0.1:7777")
	data := []byte("PK\x03\x04head")
	hosted, err := host.Register("paper-1", "pack.zip", data, HashBytes(data))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	route := Path("paper-1", hosted.SHA1)

	recorder := httptest.NewRecorder()
	host.ServeHTTP(recorder, httptest.NewRequest(http.MethodHead, route, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", recorder.Code)
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("HEAD returned %d body bytes, want none", recorder.Body.Len())
	}
	if got, want := recorder.Header().Get("Content-Length"), strconv.Itoa(len(data)); got != want {
		t.Fatalf("HEAD content length = %q, want %q", got, want)
	}

	// An unknown instance, an unknown digest and a replaced pack all 404.
	for _, path := range []string{
		Path("paper-2", hosted.SHA1),
		Path("paper-1", strings.Repeat("b", 40)),
		"/packs/paper-1",
		"/packs/paper-1/" + hosted.SHA1 + ".txt",
		"/elsewhere/paper-1/" + hosted.SHA1 + ".zip",
	} {
		recorder := httptest.NewRecorder()
		host.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", path, recorder.Code)
		}
	}

	recorder = httptest.NewRecorder()
	host.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, route, nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", recorder.Code)
	}
}

func TestHostReplacesPackPerInstanceAndUnregisters(t *testing.T) {
	host := NewHost("http://127.0.0.1:7777")
	oldData := []byte("PK\x03\x04old")
	newData := []byte("PK\x03\x04new")

	old, err := host.Register("paper-1", "pack.zip", oldData, HashBytes(oldData))
	if err != nil {
		t.Fatalf("register old: %v", err)
	}
	other, err := host.Register("paper-2", "pack.zip", oldData, HashBytes(oldData))
	if err != nil {
		t.Fatalf("register paper-2: %v", err)
	}
	upgraded, err := host.Register("paper-1", "pack.zip", newData, HashBytes(newData))
	if err != nil {
		t.Fatalf("register new: %v", err)
	}

	recorder := httptest.NewRecorder()
	host.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, Path("paper-1", old.SHA1), nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("stale URL status = %d, want 404", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	host.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, Path("paper-1", upgraded.SHA1), nil))
	if recorder.Code != http.StatusOK || string(recorder.Body.Bytes()) != string(newData) {
		t.Fatalf("upgraded URL status = %d body = %q", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	host.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, Path("paper-2", other.SHA1), nil))
	if recorder.Code != http.StatusOK || string(recorder.Body.Bytes()) != string(oldData) {
		t.Fatalf("paper-2 status = %d body = %q", recorder.Code, recorder.Body.String())
	}

	host.Unregister("paper-1")
	if _, ok := host.Get("paper-1"); ok {
		t.Fatal("paper-1 is still hosted after Unregister")
	}
	recorder = httptest.NewRecorder()
	host.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, Path("paper-1", upgraded.SHA1), nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unregistered pack status = %d, want 404", recorder.Code)
	}
	if _, ok := host.Get("paper-2"); !ok {
		t.Fatal("Unregister dropped the pack of another instance")
	}
	host.Unregister("unknown-instance")
}

func TestHostSetBaseURLRewritesLaterURLs(t *testing.T) {
	host := NewHost("")
	data := []byte("PK\x03\x04base")
	before, err := host.Register("paper-1", "pack.zip", data, "")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if before.URL != Path("paper-1", before.SHA1) {
		t.Fatalf("path-only URL = %s", before.URL)
	}

	host.SetBaseURL("http://127.0.0.1:9200/")
	if got := host.BaseURL(); got != "http://127.0.0.1:9200" {
		t.Fatalf("base url = %q", got)
	}
	after, err := host.Register("paper-1", "pack.zip", data, "")
	if err != nil {
		t.Fatalf("register again: %v", err)
	}
	if after.URL != "http://127.0.0.1:9200"+Path("paper-1", after.SHA1) {
		t.Fatalf("rewritten URL = %s", after.URL)
	}
}

func TestHashAndSortHelpers(t *testing.T) {
	data := []byte("PK\x03\x04hash")
	sum := sha1.Sum(data)
	if got := HashBytes(data); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("HashBytes = %s, want %s", got, hex.EncodeToString(sum[:]))
	}
	if _, err := NormalizeSHA1("  " + strings.ToUpper(hex.EncodeToString(sum[:])) + " "); err != nil {
		t.Fatalf("NormalizeSHA1 rejected a valid digest: %v", err)
	}

	host := NewHost("http://127.0.0.1:7777")
	for _, id := range []string{"paper-b", "paper-a", "vanilla-1"} {
		if _, err := host.Register(id, "pack.zip", data, ""); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
	}
	got := host.SortedInstances()
	want := []string{"paper-a", "paper-b", "vanilla-1"}
	if len(got) != len(want) {
		t.Fatalf("SortedInstances = %v, want %v", got, want)
	}
	if !sort.SliceIsSorted(got, func(i, j int) bool { return got[i] < got[j] }) {
		t.Fatalf("SortedInstances = %v, want sorted", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SortedInstances = %v, want %v", got, want)
		}
	}
}
