package downloader

import (
	"context"
	"errors"
	"fmt"

	"github.com/smile-minecraft/mc-dev-serve/internal/cache"
)

// pistonManifest mirrors the Mojang Piston Meta version manifest.
type pistonManifest struct {
	Latest struct {
		Release  string `json:"release"`
		Snapshot string `json:"snapshot"`
	} `json:"latest"`
	Versions []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		URL  string `json:"url"`
		SHA1 string `json:"sha1"`
	} `json:"versions"`
}

// pistonVersion mirrors the per-version descriptor from Piston Meta.
type pistonVersion struct {
	ID        string `json:"id"`
	Downloads struct {
		Server struct {
			SHA1 string `json:"sha1"`
			Size int64  `json:"size"`
			URL  string `json:"url"`
		} `json:"server"`
	} `json:"downloads"`
}

// resolveVanilla resolves the official Mojang server jar through the Piston
// Meta manifest: manifest -> version descriptor -> downloads.server.
func (d *Downloader) resolveVanilla(ctx context.Context, spec CoreSpec) (ResolvedArtifact, error) {
	var manifest pistonManifest
	if err := d.getJSON(ctx, d.vanillaManifestURL, &manifest); err != nil {
		return ResolvedArtifact{}, err
	}

	version := spec.Version
	switch {
	case isLatest(version), version == "release":
		version = manifest.Latest.Release
	case version == "snapshot":
		version = manifest.Latest.Snapshot
	}
	if version == "" {
		return ResolvedArtifact{}, errors.New("downloader: piston manifest has no matching latest version")
	}

	versionURL := ""
	for _, entry := range manifest.Versions {
		if entry.ID == version {
			versionURL = entry.URL
			break
		}
	}
	if versionURL == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: vanilla version %q is not listed in the piston manifest", version)
	}

	var descriptor pistonVersion
	if err := d.getJSON(ctx, versionURL, &descriptor); err != nil {
		return ResolvedArtifact{}, err
	}
	server := descriptor.Downloads.Server
	if server.URL == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: vanilla %s publishes no server download", version)
	}
	if server.SHA1 == "" {
		return ResolvedArtifact{}, fmt.Errorf("downloader: vanilla %s publishes no sha1 checksum for the server download", version)
	}

	return ResolvedArtifact{
		Core:     CoreVanilla,
		Version:  version,
		URL:      server.URL,
		Filename: filenameFromURL(server.URL, "server-"+version+".jar"),
		Checksum: server.SHA1,
		HashAlgo: cache.AlgoSHA1,
	}, nil
}
