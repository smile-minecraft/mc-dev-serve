package instance

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/downloader"
	"github.com/smile-minecraft/mc-dev-serve/internal/runtime"
)

// DownloaderArtifacts adapts the shared cache downloader to ArtifactProvider.
type DownloaderArtifacts struct {
	downloader *downloader.Downloader
}

// NewDownloaderArtifacts wraps a downloader as an ArtifactProvider.
func NewDownloaderArtifacts(d *downloader.Downloader) *DownloaderArtifacts {
	return &DownloaderArtifacts{downloader: d}
}

// FetchCore resolves and downloads the requested core into the shared cache.
func (p *DownloaderArtifacts) FetchCore(ctx context.Context, spec CoreSpec) (CoreArtifact, error) {
	if p == nil || p.downloader == nil {
		return CoreArtifact{}, errors.New("instance: downloader is not configured")
	}
	version := strings.TrimSpace(spec.Version)
	if version == "" {
		version = downloader.LatestVersion
	}
	fetched, err := p.downloader.FetchCore(ctx, downloader.CoreSpec{
		Core:    spec.Core,
		Version: version,
		Build:   spec.Build,
	})
	if err != nil {
		return CoreArtifact{}, err
	}
	artifact := fetched.Artifact
	filename := strings.TrimSpace(artifact.Filename)
	if filename == "" {
		filename = filepath.Base(fetched.Path)
	}
	return CoreArtifact{
		Core:       artifact.Core,
		Version:    artifact.Version,
		Build:      artifact.Build,
		Filename:   filepath.Base(filename),
		Path:       fetched.Path,
		Executable: artifact.Executable,
	}, nil
}

// RuntimeJavas adapts the shared JRE manager to RuntimeProvider.
type RuntimeJavas struct {
	runtime *runtime.Manager
}

// NewRuntimeJavas wraps a JRE manager as a RuntimeProvider.
func NewRuntimeJavas(m *runtime.Manager) *RuntimeJavas {
	return &RuntimeJavas{runtime: m}
}

// EnsureJava provisions a JVM that can run the given Minecraft version.
func (p *RuntimeJavas) EnsureJava(ctx context.Context, mcVersion string, majorOverride int) (JavaRuntime, error) {
	if p == nil || p.runtime == nil {
		return JavaRuntime{}, errors.New("instance: runtime manager is not configured")
	}
	rt, err := p.runtime.EnsureForMinecraft(ctx, mcVersion, majorOverride)
	if err != nil {
		return JavaRuntime{}, err
	}
	return JavaRuntime{JavaPath: rt.JavaPath, Home: rt.Home, Major: rt.Major}, nil
}
