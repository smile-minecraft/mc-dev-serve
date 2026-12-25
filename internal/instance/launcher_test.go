package instance

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smile-minecraft/mc-dev-serve/internal/world"
)

func TestDefaultLauncherJVMCommandEnforcesQuota(t *testing.T) {
	quota, err := NewQuota(1536, 2)
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	spec := LaunchSpec{
		InstanceID: "paper-1",
		Core:       "paper",
		Directory:  t.TempDir(),
		Artifact:   CoreArtifact{Filename: "paper.jar", Path: filepath.Join(t.TempDir(), "paper.jar")},
		JavaPath:   "/opt/java/bin/java",
		Quota:      quota,
		Port:       25565,
		RconPort:   25575,
		World:      world.DeterministicOptions{Core: "paper"},
		JVM:        true,
	}
	cmd, err := DefaultLauncher{}.Command(context.Background(), spec)
	if err != nil {
		t.Fatalf("command: %v", err)
	}
	if cmd.Path != "/opt/java/bin/java" {
		t.Fatalf("command path = %q", cmd.Path)
	}
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{"-Xmx1536M", "-Xms768M", "-XX:ActiveProcessorCount=2", "-jar " + spec.Artifact.Path, "nogui"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	if cmd.Dir != spec.Directory {
		t.Fatalf("command dir = %q, want %q", cmd.Dir, spec.Directory)
	}
	env := strings.Join(cmd.Env, " ")
	if !strings.Contains(env, "MC_DEV_SERVE_MEMORY_MB=1536") {
		t.Fatalf("missing quota env in %q", env)
	}
}

func TestDefaultLauncherRunsNonJVMCoreDirectly(t *testing.T) {
	quota, err := NewQuota(1024, 1)
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	artifact := filepath.Join(t.TempDir(), "pumpkin")
	spec := LaunchSpec{
		InstanceID: "pumpkin-1",
		Core:       "pumpkin",
		Directory:  t.TempDir(),
		Artifact:   CoreArtifact{Filename: "pumpkin", Path: artifact, Executable: true},
		Quota:      quota,
		Port:       25567,
		World:      world.DeterministicOptions{Core: "pumpkin"},
		JVM:        false,
	}
	cmd, err := DefaultLauncher{}.Command(context.Background(), spec)
	if err != nil {
		t.Fatalf("command: %v", err)
	}
	if cmd.Path != artifact {
		t.Fatalf("command path = %q, want %q", cmd.Path, artifact)
	}
	if len(cmd.Args) != 1 {
		t.Fatalf("expected a bare executable invocation, got %v", cmd.Args)
	}
	if env := strings.Join(cmd.Env, " "); !strings.Contains(env, "MC_DEV_SERVE_CPU_QUOTA=1") {
		t.Fatalf("missing quota env in %q", env)
	}
}

func TestDefaultLauncherRequiresJavaForJVMCore(t *testing.T) {
	spec := LaunchSpec{
		InstanceID: "paper-1",
		Core:       "paper",
		Directory:  t.TempDir(),
		Artifact:   CoreArtifact{Filename: "paper.jar", Path: filepath.Join(t.TempDir(), "paper.jar")},
		JVM:        true,
	}
	launcher := DefaultLauncher{}
	if _, err := launcher.Command(context.Background(), spec); err == nil {
		t.Fatal("expected an error when no java runtime is available")
	}
	if _, err := launcher.Command(context.Background(), LaunchSpec{JVM: true}); err == nil {
		t.Fatal("expected an error when the artifact path is missing")
	}
}
