package world

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultSnapshotDir is the clean snapshot directory created inside every
	// instance directory.
	DefaultSnapshotDir = ".snapshot"
	// DefaultPreserved is the entry a reset never captures and never removes:
	// the console log survives a world reset so the restart stays debuggable.
	DefaultPreserved = "logs"

	snapshotStagingSuffix = ".new"
	snapshotBackupSuffix  = ".old"
)

// SnapshotOptions configures a SnapshotManager.
type SnapshotOptions struct {
	// Dir is the snapshot directory name inside an instance directory. It
	// defaults to DefaultSnapshotDir.
	Dir string
	// Preserve lists top-level entries that are neither captured nor removed,
	// for example logs, plugins or the provisioned core artifact.
	Preserve []string
}

// SnapshotManager captures the clean state of an instance directory and
// restores it in place. It only ever touches paths below the instance
// directory it is given, so restoring a world on the container tmpfs can never
// write back into a host bind mount.
type SnapshotManager struct {
	dir      string
	preserve map[string]bool
}

// NewSnapshotManager builds a SnapshotManager with defaults for unset options.
func NewSnapshotManager(opts SnapshotOptions) *SnapshotManager {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = DefaultSnapshotDir
	}
	preserve := make(map[string]bool, len(opts.Preserve)+3)
	preserve[dir] = true
	preserve[dir+snapshotStagingSuffix] = true
	preserve[dir+snapshotBackupSuffix] = true
	if len(opts.Preserve) == 0 {
		preserve[DefaultPreserved] = true
	}
	for _, name := range opts.Preserve {
		if name = strings.TrimSpace(name); name != "" {
			preserve[name] = true
		}
	}
	return &SnapshotManager{dir: dir, preserve: preserve}
}

// Dir returns the snapshot directory of an instance directory.
func (m *SnapshotManager) Dir(instanceDir string) string {
	return filepath.Join(instanceDir, m.dir)
}

// HasSnapshot reports whether instanceDir holds a complete snapshot.
func (m *SnapshotManager) HasSnapshot(instanceDir string) bool {
	info, err := os.Stat(m.Dir(instanceDir))
	return err == nil && info.IsDir()
}

// CaptureInfo describes one captured snapshot.
type CaptureInfo struct {
	// Directory is the absolute snapshot directory.
	Directory string
	// Files is the number of regular files captured.
	Files int
	// Bytes is the number of bytes captured.
	Bytes int64
	// Duration is how long the capture took.
	Duration time.Duration
}

// Capture records the clean world and configuration of instanceDir. Volatile
// output (the console log) and the preserved entries are left out, so the
// snapshot holds exactly the state a reset must restore.
func (m *SnapshotManager) Capture(instanceDir string) (CaptureInfo, error) {
	start := time.Now()
	root, err := m.resolve(instanceDir)
	if err != nil {
		return CaptureInfo{}, err
	}

	snapshot := filepath.Join(root, m.dir)
	staging := snapshot + snapshotStagingSuffix
	if err := os.RemoveAll(staging); err != nil {
		return CaptureInfo{}, fmt.Errorf("world: clear staging snapshot %s: %w", staging, err)
	}
	if err := os.MkdirAll(staging, dirPerm); err != nil {
		return CaptureInfo{}, fmt.Errorf("world: prepare staging snapshot %s: %w", staging, err)
	}

	files, bytes, err := copyTree(root, staging, m.preserve)
	if err != nil {
		_ = os.RemoveAll(staging)
		return CaptureInfo{}, err
	}

	previous := snapshot + snapshotBackupSuffix
	if err := os.RemoveAll(previous); err != nil {
		_ = os.RemoveAll(staging)
		return CaptureInfo{}, fmt.Errorf("world: clear previous snapshot %s: %w", previous, err)
	}
	if _, statErr := os.Stat(snapshot); statErr == nil {
		if err := os.Rename(snapshot, previous); err != nil {
			_ = os.RemoveAll(staging)
			return CaptureInfo{}, fmt.Errorf("world: rotate snapshot %s: %w", snapshot, err)
		}
	}
	if err := os.Rename(staging, snapshot); err != nil {
		if _, statErr := os.Stat(previous); statErr == nil {
			_ = os.Rename(previous, snapshot)
		}
		_ = os.RemoveAll(staging)
		return CaptureInfo{}, fmt.Errorf("world: install snapshot %s: %w", snapshot, err)
	}
	_ = os.RemoveAll(previous)

	return CaptureInfo{
		Directory: snapshot,
		Files:     files,
		Bytes:     bytes,
		Duration:  time.Since(start),
	}, nil
}

// Restore drops every dirty entry of instanceDir and copies the clean snapshot
// back. It reports how long the restore took, which is the number the daemon
// publishes as the reset duration.
func (m *SnapshotManager) Restore(instanceDir string) (time.Duration, error) {
	start := time.Now()
	root, err := m.resolve(instanceDir)
	if err != nil {
		return 0, err
	}
	snapshot := filepath.Join(root, m.dir)
	info, err := os.Stat(snapshot)
	if err != nil {
		return 0, fmt.Errorf("world: snapshot %s: %w", snapshot, err)
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("world: snapshot %s is not a directory", snapshot)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, fmt.Errorf("world: read %s: %w", root, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if m.preserve[name] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
			return 0, fmt.Errorf("world: clear %s: %w", filepath.Join(root, name), err)
		}
	}

	if _, _, err := copyTree(snapshot, root, nil); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

// Discard removes the snapshot of instanceDir.
func (m *SnapshotManager) Discard(instanceDir string) error {
	if strings.TrimSpace(instanceDir) == "" {
		return errors.New("world: instance directory is required")
	}
	return os.RemoveAll(m.Dir(instanceDir))
}

// resolve validates that instanceDir names an existing directory that is safe
// to snapshot in place.
func (m *SnapshotManager) resolve(instanceDir string) (string, error) {
	if strings.TrimSpace(instanceDir) == "" {
		return "", errors.New("world: instance directory is required")
	}
	abs, err := filepath.Abs(instanceDir)
	if err != nil {
		return "", fmt.Errorf("world: resolve %q: %w", instanceDir, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("world: inspect %s: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("world: %s is not a directory", abs)
	}
	if filepath.Dir(abs) == abs {
		return "", fmt.Errorf("world: refusing to snapshot the filesystem root %s", abs)
	}
	return abs, nil
}

// copyTree copies src into dst, skipping top-level entries listed in skip.
// Directories are recreated, regular files are copied, and anything else
// (sockets, devices, symlinks) is left out of the snapshot.
func copyTree(src, dst string, skip map[string]bool) (int, int64, error) {
	buf := make([]byte, 256*1024)
	var files int
	var total int64

	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, dirPerm)
		}
		top := rel
		if i := strings.IndexByte(rel, filepath.Separator); i >= 0 {
			top = rel[:i]
		}
		if skip[top] {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, dirPerm)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return copyFile(path, target, info.Mode().Perm(), buf, &files, &total)
	})
	return files, total, err
}

func copyFile(src, dst string, perm fs.FileMode, buf []byte, files *int, total *int64) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("world: open %s: %w", src, err)
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), dirPerm); err != nil {
		return fmt.Errorf("world: prepare %s: %w", filepath.Dir(dst), err)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("world: create %s: %w", dst, err)
	}
	n, err := io.CopyBuffer(out, in, buf)
	if err != nil {
		_ = out.Close()
		return fmt.Errorf("world: copy %s to %s: %w", src, dst, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("world: close %s: %w", dst, err)
	}
	*files++
	*total += n
	return nil
}
