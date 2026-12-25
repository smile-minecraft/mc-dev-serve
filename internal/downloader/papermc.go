package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

// paperDownload is the download entry shape shared by the PaperMC Fill API v3
// and the legacy v2 API.
type paperDownload struct {
	Name      string            `json:"name"`
	URL       string            `json:"url"`
	SHA256    string            `json:"sha256"`
	Checksums map[string]string `json:"checksums"`
	Size      int64             `json:"size"`
}

// paperBuildV3 mirrors a Fill API v3 build entry.
type paperBuildV3 struct {
	ID        int                      `json:"id"`
	Build     int                      `json:"build"`
	Channel   string                   `json:"channel"`
	Downloads map[string]paperDownload `json:"downloads"`
}

// paperBuildV2 mirrors a legacy v2 build entry.
type paperBuildV2 struct {
	Build     int    `json:"build"`
	Channel   string `json:"channel"`
	Downloads struct {
		Application *paperDownload `json:"application"`
		Server      *paperDownload `json:"server"`
	} `json:"downloads"`
}

// paperBuild is the normalized build description both API generations map onto.
type paperBuild struct {
	Number  int
	Channel string
	Name    string
	URL     string
	SHA256  string
}

// paperBases lists the Fill API endpoints to try, newest generation first. The
// legacy endpoint is only consulted when the newer one answers 404, which keeps
// projects that have not been migrated yet working.
func (d *Downloader) paperBases() []string {
	bases := make([]string, 0, 2)
	seen := make(map[string]bool, 2)
	for _, base := range []string{d.paperV3Base, d.paperV2Base} {
		trimmed := trimBase(base)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		bases = append(bases, trimmed)
	}
	return bases
}

// resolvePaperMC resolves paper, folia and velocity through the PaperMC Fill
// API (v3) with a fallback to the legacy v2 API.
func (d *Downloader) resolvePaperMC(ctx context.Context, spec CoreSpec) (ResolvedArtifact, error) {
	var errs []error
	for _, base := range d.paperBases() {
		artifact, err := d.resolvePaperAt(ctx, base, spec)
		if err == nil {
			return artifact, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", base, err))
		if !isNotFound(err) {
			break
		}
	}
	if len(errs) == 0 {
		return ResolvedArtifact{}, fmt.Errorf("downloader: no PaperMC API endpoint is configured for %s", spec.Core)
	}
	return ResolvedArtifact{}, fmt.Errorf("downloader: resolve %s %s: %w", spec.Core, versionLabel(spec.Version), errors.Join(errs...))
}

func (d *Downloader) resolvePaperAt(ctx context.Context, base string, spec CoreSpec) (ResolvedArtifact, error) {
	project := spec.Core
	apiV3 := strings.HasSuffix(base, "/v3")

	version := spec.Version
	if isLatest(version) {
		latest, err := d.paperLatestVersion(ctx, base, project)
		if err != nil {
			return ResolvedArtifact{}, err
		}
		version = latest
	}

	builds, err := d.paperBuilds(ctx, base, project, version, apiV3)
	if err != nil {
		return ResolvedArtifact{}, err
	}
	if len(builds) == 0 {
		return ResolvedArtifact{}, fmt.Errorf("downloader: %s %s publishes no downloadable builds", project, version)
	}

	build, err := selectPaperBuild(builds, spec.Build)
	if err != nil {
		return ResolvedArtifact{}, fmt.Errorf("downloader: %s %s: %w", project, version, err)
	}
	if build.SHA256 == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: %s %s build %d publishes no sha256 checksum", project, version, build.Number)
	}

	filename := build.Name
	if filename == "" {
		filename = filenameFromURL(build.URL, fmt.Sprintf("%s-%s-%d.jar", project, version, build.Number))
	}
	downloadURL := build.URL
	if downloadURL == "" {
		downloadURL = fmt.Sprintf("%s/projects/%s/versions/%s/builds/%d/downloads/%s",
			base, url.PathEscape(project), url.PathEscape(version), build.Number, url.PathEscape(filename))
	}

	return ResolvedArtifact{
		Core:     project,
		Version:  version,
		Build:    strconv.Itoa(build.Number),
		URL:      downloadURL,
		Filename: filename,
		Checksum: build.SHA256,
		HashAlgo: cache.AlgoSHA256,
	}, nil
}

func (d *Downloader) paperLatestVersion(ctx context.Context, base, project string) (string, error) {
	endpoint := fmt.Sprintf("%s/projects/%s", base, url.PathEscape(project))
	var raw json.RawMessage
	if err := d.getJSON(ctx, endpoint, &raw); err != nil {
		return "", err
	}
	versions, err := extractPaperVersions(raw)
	if err != nil {
		return "", fmt.Errorf("downloader: %s: %w", endpoint, err)
	}
	if len(versions) == 0 {
		return "", fmt.Errorf("downloader: %s publishes no versions", project)
	}
	return latestVersionString(versions), nil
}

// extractPaperVersions accepts both the v2 array shape ({"versions":[...]}) and
// the v3 map shape ({"versions":{"1.21.4":[...]}}).
func extractPaperVersions(raw json.RawMessage) ([]string, error) {
	var envelope struct {
		Versions json.RawMessage `json:"versions"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode project: %w", err)
	}
	if len(envelope.Versions) == 0 {
		return nil, errors.New("project response has no versions field")
	}

	var list []string
	if err := json.Unmarshal(envelope.Versions, &list); err == nil {
		return list, nil
	}

	var grouped map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Versions, &grouped); err != nil {
		return nil, fmt.Errorf("decode project versions: %w", err)
	}
	versions := make([]string, 0, len(grouped))
	for version := range grouped {
		versions = append(versions, version)
	}
	sort.Strings(versions)
	return versions, nil
}

func (d *Downloader) paperBuilds(ctx context.Context, base, project, version string, apiV3 bool) ([]paperBuild, error) {
	endpoint := fmt.Sprintf("%s/projects/%s/versions/%s/builds", base, url.PathEscape(project), url.PathEscape(version))

	if !apiV3 {
		var payload struct {
			Builds []paperBuildV2 `json:"builds"`
		}
		if err := d.getJSON(ctx, endpoint, &payload); err != nil {
			return nil, err
		}
		builds := make([]paperBuild, 0, len(payload.Builds))
		for _, item := range payload.Builds {
			download := item.Downloads.Application
			if download == nil {
				download = item.Downloads.Server
			}
			if download == nil || download.Name == "" {
				continue
			}
			builds = append(builds, paperBuild{
				Number:  item.Build,
				Channel: item.Channel,
				Name:    download.Name,
				URL: fmt.Sprintf("%s/projects/%s/versions/%s/builds/%d/downloads/%s",
					base, url.PathEscape(project), url.PathEscape(version), item.Build, url.PathEscape(download.Name)),
				SHA256: download.SHA256,
			})
		}
		return builds, nil
	}

	var raw json.RawMessage
	if err := d.getJSON(ctx, endpoint, &raw); err != nil {
		return nil, err
	}
	items, err := extractPaperBuilds(raw)
	if err != nil {
		return nil, fmt.Errorf("downloader: %s: %w", endpoint, err)
	}

	builds := make([]paperBuild, 0, len(items))
	for _, item := range items {
		number := item.ID
		if number == 0 {
			number = item.Build
		}
		if number == 0 {
			continue
		}
		download, ok := pickPaperDownload(item.Downloads)
		if !ok {
			continue
		}
		sum := download.Checksums["sha256"]
		if sum == "" {
			sum = download.SHA256
		}
		name := download.Name
		if name == "" {
			name = filenameFromURL(download.URL, fmt.Sprintf("%s-%s-%d.jar", project, version, number))
		}
		link := download.URL
		if link == "" {
			link = fmt.Sprintf("%s/projects/%s/versions/%s/builds/%d/downloads/%s",
				base, url.PathEscape(project), url.PathEscape(version), number, url.PathEscape(name))
		}
		builds = append(builds, paperBuild{
			Number:  number,
			Channel: item.Channel,
			Name:    name,
			URL:     link,
			SHA256:  sum,
		})
	}
	return builds, nil
}

// extractPaperBuilds accepts a bare array (v3) and an object with a builds
// array, so a proxy that rewrites the payload shape still works.
func extractPaperBuilds(raw json.RawMessage) ([]paperBuildV3, error) {
	var list []paperBuildV3
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var envelope struct {
		Builds []paperBuildV3 `json:"builds"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode builds: %w", err)
	}
	return envelope.Builds, nil
}

func pickPaperDownload(downloads map[string]paperDownload) (paperDownload, bool) {
	if len(downloads) == 0 {
		return paperDownload{}, false
	}
	for _, key := range []string{"server:default", "server", "application", "default"} {
		if download, ok := downloads[key]; ok {
			return download, true
		}
	}
	keys := make([]string, 0, len(downloads))
	for key := range downloads {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if strings.HasPrefix(key, "server") {
			return downloads[key], true
		}
	}
	for _, key := range keys {
		if strings.HasPrefix(key, "application") {
			return downloads[key], true
		}
	}
	return downloads[keys[0]], true
}

func selectPaperBuild(builds []paperBuild, want string) (paperBuild, error) {
	if isLatest(want) {
		var best paperBuild
		found := false
		for _, build := range builds {
			if !isPreferredChannel(build.Channel) {
				continue
			}
			if !found || build.Number > best.Number {
				best, found = build, true
			}
		}
		if !found {
			for _, build := range builds {
				if !found || build.Number > best.Number {
					best, found = build, true
				}
			}
		}
		if !found {
			return paperBuild{}, errors.New("no builds available")
		}
		return best, nil
	}

	number, err := strconv.Atoi(want)
	if err != nil {
		return paperBuild{}, fmt.Errorf("build %q is not a build number", want)
	}
	for _, build := range builds {
		if build.Number == number {
			return build, nil
		}
	}
	return paperBuild{}, fmt.Errorf("build %d is not available", number)
}

func isPreferredChannel(channel string) bool {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "", "default", "stable", "recommended":
		return true
	default:
		return false
	}
}

func isNotFound(err error) bool {
	var statusErr *StatusError
	return errors.As(err, &statusErr) && statusErr.NotFound()
}
