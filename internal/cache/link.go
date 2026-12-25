package cache

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LinkOrSymlink makes dst refer to src without copying the artifact bytes.
//
// A hardlink is preferred: it costs no extra disk space and shares the same
// inode, which is what keeps several instances started from /cache from
// duplicating a 50 MB server jar. Hardlinks cannot cross filesystems, and the
// shared cache volume and the ephemeral work directory are usually separate
// mounts, so a symlink is used as the fallback. Any pre-existing dst is
// replaced.
func LinkOrSymlink(src, dst string) error {
	return linkOrSymlink(src, dst, os.Link)
}

func linkOrSymlink(src, dst string, link func(oldname, newname string) error) error {
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("cache: link source %s: %w", src, err)
	}
	if info.IsDir() {
		return fmt.Errorf("cache: link source %s is a directory", src)
	}
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, dirPerm); err != nil {
		return fmt.Errorf("cache: prepare %s: %w", parent, err)
	}
	if err := removeExisting(dst); err != nil {
		return err
	}

	if err := link(src, dst); err != nil {
		// EXDEV (cross-device link) is the expected failure when /cache is a
		// volume and /work is a tmpfs. Fall back to a symlink so instances
		// still share a single copy instead of duplicating the file.
		if symErr := os.Symlink(src, dst); symErr != nil {
			return fmt.Errorf("cache: link %s to %s: hardlink failed (%w), symlink failed (%v)", dst, src, err, symErr)
		}
		return nil
	}
	return nil
}

func removeExisting(dst string) error {
	info, err := os.Lstat(dst)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cache: inspect %s: %w", dst, err)
	}
	if info.IsDir() {
		return fmt.Errorf("cache: %s is a directory", dst)
	}
	if err := os.Remove(dst); err != nil {
		return fmt.Errorf("cache: replace %s: %w", dst, err)
	}
	return nil
}
