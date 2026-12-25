package tests

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/cli"
	"github.com/smile-minecraft/mc-dev-serve/internal/client"
	"github.com/smile-minecraft/mc-dev-serve/internal/mcp"
	"github.com/smile-minecraft/mc-dev-serve/internal/packhost"
	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// sha1Hex returns the lowercase hex SHA-1 of a pack payload.
func sha1Hex(payload []byte) string {
	sum := sha1.Sum(payload)
	return hex.EncodeToString(sum[:])
}

// writePackFixture writes one pack archive plus the mc-asset manifest.json that
// describes it and returns the manifest path.
func writePackFixture(t *testing.T, version string, payload []byte) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pack-"+version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir pack fixture: %v", err)
	}
	archive := "mc-asset-" + version + ".zip"
	if err := os.WriteFile(filepath.Join(dir, archive), payload, 0o644); err != nil {
		t.Fatalf("write pack archive: %v", err)
	}
	manifest := map[string]any{
		"name":    "BloodCraft Test Pack",
		"version": version,
		"format":  "zip",
		"zip":     archive,
		"sha1":    sha1Hex(payload),
		"size":    len(payload),
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	path := filepath.Join(dir, packhost.ManifestFileName)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return path
}

// downloadPack fetches one hosted pack URL and returns the status, the body
// and the response headers.
func downloadPack(t *testing.T, method, url string) (int, []byte, http.Header) {
	t.Helper()
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("build %s %s: %v", method, url, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, url, err)
	}
	return response.StatusCode, body, response.Header
}

// assertHostedPack checks one hosted pack download against the fixture bytes.
func assertHostedPack(t *testing.T, url string, payload []byte) {
	t.Helper()
	status, body, header := downloadPack(t, http.MethodGet, url)
	if status != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", url, status)
	}
	if !reflect.DeepEqual(body, payload) {
		t.Fatalf("GET %s returned %d bytes (%q), want the %d pack bytes", url, len(body), body, len(payload))
	}
	if got := sha1Hex(body); got != sha1Hex(payload) {
		t.Fatalf("downloaded pack sha1 = %s, want %s", got, sha1Hex(payload))
	}
	if got := header.Get("Content-Type"); got != "application/zip" {
		t.Fatalf("GET %s content type = %q, want application/zip", url, got)
	}
	if got, want := header.Get("ETag"), "\""+sha1Hex(payload)+"\""; got != want {
		t.Fatalf("GET %s etag = %q, want %q", url, got, want)
	}

	status, body, header = downloadPack(t, http.MethodHead, url)
	if status != http.StatusOK {
		t.Fatalf("HEAD %s status = %d, want 200", url, status)
	}
	if len(body) != 0 {
		t.Fatalf("HEAD %s returned %d body bytes, want none", url, len(body))
	}
	if got := header.Get("Content-Type"); got != "application/zip" {
		t.Fatalf("HEAD %s content type = %q, want application/zip", url, got)
	}
}

// assertPropertiesPack checks the resource pack keys of one instance.
func assertPropertiesPack(t *testing.T, directory, url, digest string) {
	t.Helper()
	properties, err := world.ReadServerProperties(directory)
	if err != nil {
		t.Fatalf("read server.properties of %s: %v", directory, err)
	}
	if got := properties[world.ResourcePackKey]; got != url {
		t.Fatalf("%s: %s = %q, want %q", directory, world.ResourcePackKey, got, url)
	}
	if got := properties[world.ResourcePackSHA1Key]; got != digest {
		t.Fatalf("%s: %s = %q, want %q", directory, world.ResourcePackSHA1Key, got, digest)
	}
	raw, err := os.ReadFile(filepath.Join(directory, world.ServerPropertiesName))
	if err != nil {
		t.Fatalf("read server.properties of %s: %v", directory, err)
	}
	if !strings.Contains(string(raw), world.ResourcePackKey+"="+url) {
		t.Fatalf("%s: server.properties does not carry %s=%s", directory, world.ResourcePackKey, url)
	}
}

// TestPhase3ManifestAndSHA1 splits a valid manifest from a tampered archive.
func TestPhase3ManifestAndSHA1(t *testing.T) {
	payload := []byte("PK\x03\x04phase3-pack-v1")
	manifestPath := writePackFixture(t, "1.0.0", payload)
	digest := sha1Hex(payload)

	manifest, err := packhost.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if manifest.SHA1 != digest || manifest.Name != "BloodCraft Test Pack" || manifest.Version != "1.0.0" {
		t.Fatalf("manifest = %+v, want sha1 %s", manifest, digest)
	}
	if manifest.ArchivePath != filepath.Join(filepath.Dir(manifestPath), "mc-asset-1.0.0.zip") {
		t.Fatalf("archive path = %s, want the archive next to the manifest", manifest.ArchivePath)
	}

	pack, err := packhost.LoadPack(manifestPath)
	if err != nil {
		t.Fatalf("LoadPack(manifest): %v", err)
	}
	if pack.SHA1 != digest || !reflect.DeepEqual(pack.Data, payload) || pack.Version() != "1.0.0" {
		t.Fatalf("pack from manifest = %+v", pack)
	}

	// Tampering with the archive after the manifest was written is fatal.
	tampered := []byte("PK\x03\x04phase3-pack-tampered")
	if err := os.WriteFile(manifest.ArchivePath, tampered, 0o644); err != nil {
		t.Fatalf("tamper archive: %v", err)
	}
	_, err = packhost.LoadManifest(manifestPath)
	if !errors.Is(err, packhost.ErrSHA1Mismatch) {
		t.Fatalf("LoadManifest on a tampered archive error = %v, want ErrSHA1Mismatch", err)
	}
	if !strings.Contains(err.Error(), digest) || !strings.Contains(err.Error(), sha1Hex(tampered)) {
		t.Fatalf("error %q must report the expected %s and the actual %s", err, digest, sha1Hex(tampered))
	}
	if _, err := client.ReadPackUpload(manifestPath); err == nil {
		t.Fatal("ReadPackUpload accepted a tampered archive")
	}

	// A bare zip is hashed directly and needs no manifest.
	zipOnly, err := packhost.LoadPack(filepath.Join(filepath.Dir(manifestPath), "mc-asset-1.0.0.zip"))
	if err != nil {
		t.Fatalf("LoadPack(zip): %v", err)
	}
	if zipOnly.SHA1 != sha1Hex(tampered) || zipOnly.Filename != "mc-asset-1.0.0.zip" {
		t.Fatalf("pack from zip = %+v", zipOnly)
	}
}

// TestPhase3StartPackHostsOverHTTP starts an instance with a pack, downloads it
// from the built-in daemon HTTP host and checks server.properties.
func TestPhase3StartPackHostsOverHTTP(t *testing.T) {
	d := startTestDaemon(t)
	ctx := context.Background()
	ops := cli.NewOps(d.Client)

	payload := []byte("PK\x03\x04phase3-start-pack")
	digest := sha1Hex(payload)
	manifestPath := writePackFixture(t, "1.0.0", payload)

	started, err := ops.Start(ctx, cli.StartParams{
		ID:       "paper-1",
		Core:     "paper",
		MemoryMB: 1024,
		CPUs:     2,
		Pack:     manifestPath,
	})
	if err != nil {
		t.Fatalf("start with pack: %v", err)
	}
	if started.Instance.State != api.InstanceStateRunning {
		t.Fatalf("instance state = %s, want running", started.Instance.State)
	}
	hosted := started.Instance.ResourcePack
	if hosted == nil {
		t.Fatal("start summary carries no resource pack")
	}
	wantURL := d.URL + packhost.Path("paper-1", digest)
	if hosted.URL != wantURL {
		t.Fatalf("resource pack URL = %s, want %s", hosted.URL, wantURL)
	}
	if hosted.SHA1 != digest || hosted.Size != len(payload) || hosted.Filename != "mc-asset-1.0.0.zip" || hosted.Version != "1.0.0" {
		t.Fatalf("resource pack view = %+v", hosted)
	}

	assertHostedPack(t, hosted.URL, payload)
	assertPropertiesPack(t, started.Instance.Directory, wantURL, digest)

	// An instance started without a pack serves nothing and stays clean.
	other, err := ops.Start(ctx, cli.StartParams{ID: "paper-plain", Core: "paper", MemoryMB: 512, CPUs: 1})
	if err != nil {
		t.Fatalf("start without pack: %v", err)
	}
	if other.Instance.ResourcePack != nil {
		t.Fatalf("instance without a pack reports %+v", other.Instance.ResourcePack)
	}
	if status, _, _ := downloadPack(t, http.MethodGet, d.URL+packhost.Path("paper-plain", digest)); status != http.StatusNotFound {
		t.Fatalf("unhosted instance status = %d, want 404", status)
	}

	// Deleting the instance stops hosting its pack right away.
	if err := d.Client.DeleteInstance(ctx, "paper-1"); err != nil {
		t.Fatalf("delete instance: %v", err)
	}
	if status, _, _ := downloadPack(t, http.MethodGet, wantURL); status != http.StatusNotFound {
		t.Fatalf("deleted instance pack status = %d, want 404", status)
	}
}

// TestPhase3InstancesHostDifferentPackVersions runs two instances with
// different packs, upgrades one of them through deploy and asserts the other
// one is untouched.
func TestPhase3InstancesHostDifferentPackVersions(t *testing.T) {
	d := startTestDaemon(t)
	ctx := context.Background()
	ops := cli.NewOps(d.Client)

	first := []byte("PK\x03\x04phase3-pack-v1")
	second := []byte("PK\x03\x04phase3-pack-v2")
	upgrade := []byte("PK\x03\x04phase3-pack-v3")

	v1 := writePackFixture(t, "1.0.0", first)
	v2 := writePackFixture(t, "2.0.0", second)
	v3 := writePackFixture(t, "3.0.0", upgrade)

	paperV1, err := ops.Start(ctx, cli.StartParams{ID: "paper-v1", Core: "paper", MemoryMB: 512, CPUs: 1, Pack: v1})
	if err != nil {
		t.Fatalf("start paper-v1: %v", err)
	}
	paperV2, err := ops.Start(ctx, cli.StartParams{ID: "paper-v2", Core: "paper", MemoryMB: 512, CPUs: 1, Pack: v2})
	if err != nil {
		t.Fatalf("start paper-v2: %v", err)
	}
	if paperV1.Instance.ResourcePack == nil || paperV2.Instance.ResourcePack == nil {
		t.Fatalf("packs are missing: v1=%+v v2=%+v", paperV1.Instance.ResourcePack, paperV2.Instance.ResourcePack)
	}
	if paperV1.Instance.ResourcePack.URL == paperV2.Instance.ResourcePack.URL {
		t.Fatalf("both instances share the pack URL %s", paperV1.Instance.ResourcePack.URL)
	}
	assertHostedPack(t, paperV1.Instance.ResourcePack.URL, first)
	assertHostedPack(t, paperV2.Instance.ResourcePack.URL, second)
	assertPropertiesPack(t, paperV1.Instance.Directory, paperV1.Instance.ResourcePack.URL, sha1Hex(first))
	assertPropertiesPack(t, paperV2.Instance.Directory, paperV2.Instance.ResourcePack.URL, sha1Hex(second))

	// Upgrade paper-v1 through deploy --kind pack, keeping paper-v2 on v2.
	deployed, err := ops.Deploy(ctx, cli.DeployParams{
		Instance: "paper-v1",
		File:     v3,
		Kind:     api.DeployKindPack,
		Strategy: api.DeployStrategyReload,
	})
	if err != nil {
		t.Fatalf("deploy pack: %v", err)
	}
	if deployed.Kind != api.DeployKindPack || !deployed.Reloaded {
		t.Fatalf("deploy result = %+v, want a reloaded pack deploy", deployed)
	}
	upgraded := deployed.ResourcePack
	if upgraded == nil {
		t.Fatal("pack deploy summary carries no resource pack")
	}
	wantUpgradedURL := d.URL + packhost.Path("paper-v1", sha1Hex(upgrade))
	if upgraded.URL != wantUpgradedURL || upgraded.SHA1 != sha1Hex(upgrade) || upgraded.Version != "3.0.0" {
		t.Fatalf("upgraded pack = %+v, want %s", upgraded, wantUpgradedURL)
	}
	if upgraded.URL == paperV1.Instance.ResourcePack.URL {
		t.Fatalf("pack URL did not change after the upgrade: %s", upgraded.URL)
	}
	assertHostedPack(t, upgraded.URL, upgrade)
	assertPropertiesPack(t, paperV1.Instance.Directory, wantUpgradedURL, sha1Hex(upgrade))
	if status, _, _ := downloadPack(t, http.MethodGet, paperV1.Instance.ResourcePack.URL); status != http.StatusNotFound {
		t.Fatalf("stale v1 URL status = %d, want 404 after the upgrade", status)
	}

	// paper-v2 is completely unaffected by the upgrade of paper-v1.
	untouched, err := d.Client.GetInstance(ctx, "paper-v2")
	if err != nil {
		t.Fatalf("get paper-v2: %v", err)
	}
	if untouched.ResourcePack == nil || untouched.ResourcePack.URL != paperV2.Instance.ResourcePack.URL {
		t.Fatalf("paper-v2 pack = %+v, want %s", untouched.ResourcePack, paperV2.Instance.ResourcePack.URL)
	}
	if untouched.ResourcePack.SHA1 != sha1Hex(second) {
		t.Fatalf("paper-v2 pack sha1 = %s, want %s", untouched.ResourcePack.SHA1, sha1Hex(second))
	}
	assertHostedPack(t, untouched.ResourcePack.URL, second)
	assertPropertiesPack(t, paperV2.Instance.Directory, untouched.ResourcePack.URL, sha1Hex(second))

	// A wrong SHA-1 is rejected by the daemon before anything is hosted.
	tampered := base64.StdEncoding.EncodeToString([]byte("PK\x03\x04phase3-pack-v4"))
	if _, err := d.Client.DeployInstance(ctx, "paper-v1", api.DeployRequest{
		Kind:     api.DeployKindPack,
		Strategy: api.DeployStrategyReload,
		Filename: "mc-asset-4.0.0.zip",
		Content:  tampered,
		SHA1:     sha1Hex([]byte("PK\x03\x04some-other-archive")),
	}); err == nil {
		t.Fatal("deploy accepted a pack whose SHA-1 does not match")
	}
	afterFailure, err := d.Client.GetInstance(ctx, "paper-v1")
	if err != nil {
		t.Fatalf("get paper-v1: %v", err)
	}
	if afterFailure.ResourcePack == nil || afterFailure.ResourcePack.SHA1 != sha1Hex(upgrade) {
		t.Fatalf("paper-v1 pack = %+v, want it unchanged after the rejected deploy", afterFailure.ResourcePack)
	}
	assertHostedPack(t, wantUpgradedURL, upgrade)

	// A restart deploy keeps the new pack in server.properties after the restart.
	restarted, err := ops.Deploy(ctx, cli.DeployParams{
		Instance: "paper-v2",
		File:     v3,
		Kind:     api.DeployKindPack,
		Strategy: api.DeployStrategyRestart,
	})
	if err != nil {
		t.Fatalf("restart deploy pack: %v", err)
	}
	if !restarted.Restarted || restarted.State != api.InstanceStateRunning {
		t.Fatalf("restart deploy = %+v, want a running instance", restarted)
	}
	wantRestartedURL := d.URL + packhost.Path("paper-v2", sha1Hex(upgrade))
	if restarted.ResourcePack == nil || restarted.ResourcePack.URL != wantRestartedURL {
		t.Fatalf("restarted pack = %+v, want %s", restarted.ResourcePack, wantRestartedURL)
	}
	assertHostedPack(t, wantRestartedURL, upgrade)
	assertPropertiesPack(t, paperV2.Instance.Directory, wantRestartedURL, sha1Hex(upgrade))
}

// TestPhase3CLIJSONAndMCPPackParity asserts that the CLI --json output and the
// MCP tools describe the same hosted pack for start --pack and deploy --kind
// pack.
func TestPhase3CLIJSONAndMCPPackParity(t *testing.T) {
	d := startTestDaemon(t)

	v1 := []byte("PK\x03\x04phase3-parity-v1")
	v2 := []byte("PK\x03\x04phase3-parity-v2")
	manifestV1 := writePackFixture(t, "1.0.0", v1)
	manifestV2 := writePackFixture(t, "2.0.0", v2)

	fromCLI := runCLIJSON(t, d.URL,
		"start", "--id", "paper-cli", "--core", "paper", "--memory", "512", "--cpus", "1",
		"--pack", manifestV1)
	fromMCP := runMCPTool(t, d.URL, mcp.ToolStart, map[string]any{
		"id": "paper-mcp", "core": "paper", "memoryMb": 512, "cpus": 1, "pack": manifestV1,
	})

	cliPack := resourcePackDocument(t, fromCLI, "instance")
	mcpPack := resourcePackDocument(t, fromMCP, "instance")
	if !reflect.DeepEqual(maskPackURL(cliPack), maskPackURL(mcpPack)) {
		t.Fatalf("start --pack CLI pack %v and MCP pack %v differ", cliPack, mcpPack)
	}
	if got, want := cliPack["url"], d.URL+packhost.Path("paper-cli", sha1Hex(v1)); got != want {
		t.Fatalf("CLI pack url = %v, want %v", got, want)
	}
	if got, want := mcpPack["url"], d.URL+packhost.Path("paper-mcp", sha1Hex(v1)); got != want {
		t.Fatalf("MCP pack url = %v, want %v", got, want)
	}
	if cliPack["sha1"] != sha1Hex(v1) || mcpPack["sha1"] != sha1Hex(v1) {
		t.Fatalf("pack sha1 CLI=%v MCP=%v, want %s", cliPack["sha1"], mcpPack["sha1"], sha1Hex(v1))
	}

	cliDeploy := runCLIJSON(t, d.URL, "deploy", "paper-cli", "--kind", "pack", "--file", manifestV2)
	mcpDeploy := runMCPTool(t, d.URL, mcp.ToolDeploy, map[string]any{
		"instance": "paper-mcp", "kind": "pack", "file": manifestV2,
	})

	if got, want := jsonKeysOf(cliDeploy), jsonKeysOf(mcpDeploy); !reflect.DeepEqual(got, want) {
		t.Fatalf("deploy keys CLI=%v MCP=%v differ", got, want)
	}
	for _, field := range []string{"kind", "strategy", "filename", "bytes", "sha1", "sha256", "reloaded", "restarted", "state"} {
		if !reflect.DeepEqual(cliDeploy[field], mcpDeploy[field]) {
			t.Fatalf("deploy.%s CLI=%v MCP=%v differ", field, cliDeploy[field], mcpDeploy[field])
		}
	}
	if cliDeploy["kind"] != api.DeployKindPack || cliDeploy["sha1"] != sha1Hex(v2) {
		t.Fatalf("deploy document = %v, want a pack deploy of %s", cliDeploy, sha1Hex(v2))
	}
	if cliDeploy["reloaded"] != true {
		t.Fatalf("deploy reloaded = %v, want true", cliDeploy["reloaded"])
	}

	cliDeployPack := resourcePackOf(t, cliDeploy)
	mcpDeployPack := resourcePackOf(t, mcpDeploy)
	if !reflect.DeepEqual(maskPackURL(cliDeployPack), maskPackURL(mcpDeployPack)) {
		t.Fatalf("deploy --kind pack CLI pack %v and MCP pack %v differ", cliDeployPack, mcpDeployPack)
	}
	if cliDeployPack["sha1"] != sha1Hex(v2) || cliDeployPack["version"] != "2.0.0" {
		t.Fatalf("deployed pack = %v, want version 2.0.0 with sha1 %s", cliDeployPack, sha1Hex(v2))
	}
	if got, want := cliDeployPack["url"], d.URL+packhost.Path("paper-cli", sha1Hex(v2)); got != want {
		t.Fatalf("CLI deployed pack url = %v, want %v", got, want)
	}
	if got, want := mcpDeployPack["url"], d.URL+packhost.Path("paper-mcp", sha1Hex(v2)); got != want {
		t.Fatalf("MCP deployed pack url = %v, want %v", got, want)
	}

	// Both instances serve the upgraded pack from the daemon HTTP host.
	assertHostedPack(t, cliDeployPack["url"].(string), v2)
	assertHostedPack(t, mcpDeployPack["url"].(string), v2)
}

// resourcePackDocument extracts the resourcePack object below the named key of
// a decoded CLI or MCP document.
func resourcePackDocument(t *testing.T, document map[string]any, parent string) map[string]any {
	t.Helper()
	container, ok := document[parent].(map[string]any)
	if !ok {
		t.Fatalf("document carries no %q object: %v", parent, document)
	}
	pack, ok := container["resourcePack"].(map[string]any)
	if !ok {
		t.Fatalf("%q object carries no resourcePack: %v", parent, container)
	}
	return pack
}

// maskPackURL copies a decoded resourcePack object without its instance-scoped
// URL, so two instances of one daemon can be compared field by field.
func maskPackURL(pack map[string]any) map[string]any {
	masked := make(map[string]any, len(pack))
	for key, value := range pack {
		if key == "url" {
			masked[key] = "<url>"
			continue
		}
		masked[key] = value
	}
	return masked
}

// resourcePackOf returns the resourcePack object of a decoded deploy document.
func resourcePackOf(t *testing.T, document map[string]any) map[string]any {
	t.Helper()
	pack, ok := document["resourcePack"].(map[string]any)
	if !ok {
		t.Fatalf("document carries no resourcePack: %v", document)
	}
	return pack
}

// jsonKeysOf returns the sorted top-level keys of one decoded document.
func jsonKeysOf(document map[string]any) []string {
	keys := make([]string, 0, len(document))
	for key := range document {
		keys = append(keys, key)
	}
	sortStrings(keys)
	return keys
}
