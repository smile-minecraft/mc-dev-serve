package client

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/api"
	"github.com/smile-minecraft/mc-dev-serve/internal/packhost"
)

// MaxUploadBytes bounds the artifact a thin CLI uploads to the daemon. It
// mirrors the daemon-side limit, so an oversized file fails before the upload.
const MaxUploadBytes = 512 << 20

// DeployFileOptions configures a local artifact upload.
type DeployFileOptions struct {
	// Kind is "plugin" (default) or "core".
	Kind string
	// Strategy is "reload" (default) or "restart".
	Strategy string
	// Command overrides the console command sent for the reload strategy.
	Command string
	// Filename overrides the name the artifact is stored under.
	Filename string
}

// Artifact is a local file encoded for the daemon deploy endpoint.
type Artifact struct {
	Filename string
	// Content is the base64 payload the deploy request carries.
	Content string
	Bytes   int
}

// ReadArtifact reads a local file and encodes it for the deploy endpoint. The
// daemon runs in a container the host cannot mount, so a thin CLI has to send
// the bytes instead of a path.
func ReadArtifact(path string) (Artifact, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return Artifact{}, errors.New("artifact path is required")
	}
	info, err := os.Stat(trimmed)
	if err != nil {
		return Artifact{}, fmt.Errorf("read artifact %s: %w", path, err)
	}
	if info.IsDir() {
		return Artifact{}, fmt.Errorf("artifact %s is a directory", path)
	}
	if info.Size() > MaxUploadBytes {
		return Artifact{}, fmt.Errorf("artifact %s is %d bytes, the upload limit is %d", path, info.Size(), int64(MaxUploadBytes))
	}
	data, err := os.ReadFile(trimmed)
	if err != nil {
		return Artifact{}, fmt.Errorf("read artifact %s: %w", path, err)
	}
	return Artifact{
		Filename: filepath.Base(trimmed),
		Content:  base64.StdEncoding.EncodeToString(data),
		Bytes:    len(data),
	}, nil
}

// ReadPackUpload validates a local mc-asset resource pack on the host and
// encodes it for the daemon. A manifest.json is resolved and its archive SHA-1
// verified against the manifest; a bare .zip is hashed directly.
func ReadPackUpload(path string) (api.PackUpload, error) {
	pack, err := packhost.LoadPack(path)
	if err != nil {
		return api.PackUpload{}, err
	}
	if int64(len(pack.Data)) > MaxUploadBytes {
		return api.PackUpload{}, fmt.Errorf("pack %s is %d bytes, the upload limit is %d", path, len(pack.Data), int64(MaxUploadBytes))
	}
	return api.PackUpload{
		Filename:      pack.Filename,
		ContentBase64: base64.StdEncoding.EncodeToString(pack.Data),
		SHA1:          pack.SHA1,
		Version:       pack.Version(),
	}, nil
}

// DeployFile reads a local artifact and deploys it to one instance. A pack
// deploy accepts an mc-asset manifest.json or the pack .zip itself and carries
// the verified SHA-1 along, so the daemon rejects a tampered archive.
func (c *Client) DeployFile(ctx context.Context, id, path string, opts DeployFileOptions) (api.DeployResponse, error) {
	if strings.EqualFold(strings.TrimSpace(opts.Kind), api.DeployKindPack) {
		upload, err := ReadPackUpload(path)
		if err != nil {
			return api.DeployResponse{}, err
		}
		filename := strings.TrimSpace(opts.Filename)
		if filename == "" {
			filename = upload.Filename
		}
		return c.DeployInstance(ctx, id, api.DeployRequest{
			Kind:     api.DeployKindPack,
			Strategy: opts.Strategy,
			Command:  opts.Command,
			Filename: filename,
			Content:  upload.ContentBase64,
			SHA1:     upload.SHA1,
			Version:  upload.Version,
		})
	}

	artifact, err := ReadArtifact(path)
	if err != nil {
		return api.DeployResponse{}, err
	}
	filename := strings.TrimSpace(opts.Filename)
	if filename == "" {
		filename = artifact.Filename
	}
	return c.DeployInstance(ctx, id, api.DeployRequest{
		Kind:     opts.Kind,
		Strategy: opts.Strategy,
		Command:  opts.Command,
		Filename: filename,
		Content:  artifact.Content,
	})
}
