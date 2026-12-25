package downloader

import (
	"context"
	"fmt"
	"net/url"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

type purpurVersions struct {
	Versions []string `json:"versions"`
}

type purpurBuilds struct {
	Builds struct {
		Latest string   `json:"latest"`
		All    []string `json:"all"`
	} `json:"builds"`
}

type purpurBuild struct {
	Build string `json:"build"`
	MD5   string `json:"md5"`
}

// resolvePurpur resolves a Purpur jar through the Purpur API v2.
func (d *Downloader) resolvePurpur(ctx context.Context, spec CoreSpec) (ResolvedArtifact, error) {
	base := trimBase(d.purpurBase)

	version := spec.Version
	if isLatest(version) {
		var versions purpurVersions
		if err := d.getJSON(ctx, base+"/purpur", &versions); err != nil {
			return ResolvedArtifact{}, err
		}
		if len(versions.Versions) == 0 {
			return ResolvedArtifact{}, fmt.Errorf("downloader: purpur publishes no versions at %s/purpur", base)
		}
		version = latestVersionString(versions.Versions)
	}

	build := concreteBuild(spec.Build)
	if build == "" {
		var builds purpurBuilds
		if err := d.getJSON(ctx, fmt.Sprintf("%s/purpur/%s", base, url.PathEscape(version)), &builds); err != nil {
			return ResolvedArtifact{}, err
		}
		build = builds.Builds.Latest
	}
	if build == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: purpur %s publishes no latest build", version)
	}

	var detail purpurBuild
	if err := d.getJSON(ctx, fmt.Sprintf("%s/purpur/%s/%s", base, url.PathEscape(version), url.PathEscape(build)), &detail); err != nil {
		return ResolvedArtifact{}, err
	}
	if detail.MD5 == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: purpur %s build %s publishes no md5 checksum", version, build)
	}

	return ResolvedArtifact{
		Core:     CorePurpur,
		Version:  version,
		Build:    build,
		URL:      fmt.Sprintf("%s/purpur/%s/%s/download", base, url.PathEscape(version), url.PathEscape(build)),
		Filename: fmt.Sprintf("purpur-%s-%s.jar", version, build),
		Checksum: detail.MD5,
		HashAlgo: cache.AlgoMD5,
	}, nil
}

func trimBase(base string) string {
	for len(base) > 0 && base[len(base)-1] == '/' {
		base = base[:len(base)-1]
	}
	return base
}
