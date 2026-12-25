package cache

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func writeSource(t *testing.T, dir string) string {
	t.Helper()
	src := filepath.Join(dir, "cache.jar")
	if err := os.WriteFile(src, []byte("artifact bytes"), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	return src
}

func TestLinkOrSymlinkPrefersHardlink(t *testing.T) {
	dir := t.TempDir()
	src := writeSource(t, dir)
	dst := filepath.Join(dir, "work", "instance-1", "server.jar")

	if err := LinkOrSymlink(src, dst); err != nil {
		t.Fatalf("LinkOrSymlink: %v", err)
	}

	info, err := os.Lstat(dst)
	if err != nil {
		t.Fatalf("lstat dst: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("expected a hardlink on the same filesystem")
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat src: %v", err)
	}
	if !os.SameFile(srcInfo, info) {
		t.Fatal("expected the hardlink to share the source inode")
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(data) != "artifact bytes" {
		t.Fatalf("unexpected dst content %q", data)
	}
}

func TestLinkOrSymlinkFallsBackToSymlinkOnCrossDevice(t *testing.T) {
	dir := t.TempDir()
	src := writeSource(t, dir)
	dst := filepath.Join(dir, "work", "instance-1", "server.jar")

	crossDevice := func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EXDEV}
	}
	if err := linkOrSymlink(src, dst, crossDevice); err != nil {
		t.Fatalf("linkOrSymlink: %v", err)
	}

	info, err := os.Lstat(dst)
	if err != nil {
		t.Fatalf("lstat dst: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("expected a symlink when a hardlink crosses devices")
	}
	target, err := os.Readlink(dst)
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if target != src {
		t.Fatalf("symlink target = %s, want %s", target, src)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read through symlink: %v", err)
	}
	if string(data) != "artifact bytes" {
		t.Fatalf("unexpected content %q", data)
	}
}

func TestLinkOrSymlinkReplacesExistingDestination(t *testing.T) {
	dir := t.TempDir()
	src := writeSource(t, dir)
	dst := filepath.Join(dir, "work", "server.jar")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(dst, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale dst: %v", err)
	}

	if err := LinkOrSymlink(src, dst); err != nil {
		t.Fatalf("LinkOrSymlink: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(data) != "artifact bytes" {
		t.Fatalf("expected the destination to be replaced, got %q", data)
	}
}

func TestLinkOrSymlinkRequiresSource(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "missing.jar")
	dst := filepath.Join(dir, "work", "server.jar")

	err := LinkOrSymlink(src, dst)
	if err == nil {
		t.Fatal("expected an error for a missing source")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected a not-exist error, got %v", err)
	}
	if _, statErr := os.Lstat(dst); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a missing source must not leave a dangling destination behind: %v", statErr)
	}
}

func TestLinkOrSymlinkRejectsDirectoryDestination(t *testing.T) {
	dir := t.TempDir()
	src := writeSource(t, dir)
	dst := filepath.Join(dir, "work", "instance")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := LinkOrSymlink(src, dst); err == nil {
		t.Fatal("expected an error when the destination is a directory")
	}
}
