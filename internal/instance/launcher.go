package instance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

// CoreSpec selects the core artifact an instance runs.
type CoreSpec struct {
	Core    string
	Version string
	Build   string
}

// CoreArtifact is a resolved core file that is ready to run.
type CoreArtifact struct {
	Core       string
	Version    string
	Build      string
	Filename   string
	Path       string
	Executable bool
}

// ArtifactProvider resolves the core artifact of an instance. The production
// implementation is backed by the shared cache downloader; tests inject a stub
// so no network access is needed.
type ArtifactProvider interface {
	FetchCore(ctx context.Context, spec CoreSpec) (CoreArtifact, error)
}

// JavaRuntime is a JVM that can run a JVM core.
type JavaRuntime struct {
	JavaPath string
	Home     string
	Major    int
}

// RuntimeProvider resolves the JVM a Minecraft version needs. The production
// implementation is backed by the shared JRE manager.
type RuntimeProvider interface {
	EnsureJava(ctx context.Context, mcVersion string, majorOverride int) (JavaRuntime, error)
}

// LaunchSpec carries everything a Launcher needs to build one process command.
type LaunchSpec struct {
	InstanceID string
	Core       string
	Directory  string
	Artifact   CoreArtifact
	JavaPath   string
	Quota      Quota
	Port       int
	RconPort   int
	World      world.DeterministicOptions
	// JVM reports whether the core runs on the JVM.
	JVM bool
}

// Launcher builds the command that runs one instance. Tests substitute it to
// start a lightweight stub process instead of a real game server.
type Launcher interface {
	Command(ctx context.Context, spec LaunchSpec) (*exec.Cmd, error)
}

// DefaultLauncher runs JVM cores through java -jar and every other core
// directly from the provisioned artifact.
type DefaultLauncher struct{}

// Command builds the process command of one instance. The quota is applied
// here so no instance can start without its own heap limit and processor
// count.
func (DefaultLauncher) Command(ctx context.Context, spec LaunchSpec) (*exec.Cmd, error) {
	if strings.TrimSpace(spec.Artifact.Path) == "" {
		return nil, fmt.Errorf("instance: %s has no core artifact", spec.InstanceID)
	}
	if spec.JVM {
		if strings.TrimSpace(spec.JavaPath) == "" {
			return nil, fmt.Errorf("instance: no java runtime available for the %s core", spec.Core)
		}
		args := make([]string, 0, len(spec.Quota.JVMArgs())+3)
		args = append(args, spec.Quota.JVMArgs()...)
		args = append(args, "-jar", spec.Artifact.Path, "nogui")
		cmd := exec.CommandContext(ctx, spec.JavaPath, args...)
		cmd.Dir = spec.Directory
		cmd.Env = append(os.Environ(), spec.Quota.Env()...)
		return cmd, nil
	}
	cmd := exec.CommandContext(ctx, spec.Artifact.Path)
	cmd.Dir = spec.Directory
	cmd.Env = append(os.Environ(), spec.Quota.Env()...)
	return cmd, nil
}

// ensure the default launcher satisfies the interface.
var _ Launcher = DefaultLauncher{}

// ErrUnsupportedPlatform is returned when a core cannot run on this platform.
var ErrUnsupportedPlatform = errors.New("instance: core is not supported on this platform")
