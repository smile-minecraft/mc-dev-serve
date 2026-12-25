package runtime

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// maxExtractBytes bounds how much data a runtime archive may expand to, so a
// corrupted or hostile archive cannot fill the cache volume.
const maxExtractBytes = 2 << 30

// extractTarGz unpacks a .tar.gz archive into dest, stripping the single
// top-level directory that release archives wrap their contents in.
//
// Entries that would land outside dest (absolute paths, ".." components, or
// symlinks pointing out of the tree) abort the extraction, so a malicious or
// corrupted archive cannot write outside the cache directory.
func extractTarGz(archivePath, dest string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("runtime: open archive %s: %w", archivePath, err)
	}
	defer file.Close()

	gz, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("runtime: read archive %s: %w", archivePath, err)
	}
	defer gz.Close()

	reader := tar.NewReader(gz)
	root := ""
	var written int64

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("runtime: read archive entry: %w", err)
		}

		name := header.Name
		if root == "" {
			trimmed := strings.Trim(name, "/")
			if header.Typeflag == tar.TypeDir && trimmed != "" && !strings.Contains(trimmed, "/") {
				root = trimmed
				continue
			}
		}
		if root != "" {
			switch {
			case name == root || name == root+"/":
				continue
			case strings.HasPrefix(name, root+"/"):
				name = strings.TrimPrefix(name, root+"/")
			}
		}
		if name == "" {
			continue
		}

		cleaned, err := safeArchivePath(name)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(cleaned))
		if !isWithin(dest, target) {
			return fmt.Errorf("runtime: archive entry %q escapes %s", header.Name, dest)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("runtime: create %s: %w", target, err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("runtime: create %s: %w", filepath.Dir(target), err)
			}
			n, err := writeArchiveFile(target, reader, header, maxExtractBytes-written)
			if err != nil {
				return err
			}
			written += n
		case tar.TypeSymlink:
			if err := writeArchiveSymlink(target, header.Linkname, dest); err != nil {
				return err
			}
		case tar.TypeLink:
			linkPath, err := safeArchivePath(header.Linkname)
			if err != nil {
				return err
			}
			source := filepath.Join(dest, filepath.FromSlash(linkPath))
			if !isWithin(dest, source) {
				return fmt.Errorf("runtime: archive hardlink %q escapes %s", header.Linkname, dest)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("runtime: create %s: %w", filepath.Dir(target), err)
			}
			_ = os.Remove(target)
			if err := os.Link(source, target); err != nil {
				return fmt.Errorf("runtime: link %s: %w", target, err)
			}
		default:
			// Devices, fifos and other entry types are not part of a JRE.
		}
	}
	return nil
}

// safeArchivePath cleans an archive entry name and rejects anything that could
// escape the extraction root.
func safeArchivePath(name string) (string, error) {
	if strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("runtime: archive entry %q contains a NUL byte", name)
	}
	cleaned := path.Clean(strings.TrimSpace(strings.ReplaceAll(name, "\\", "/")))
	switch {
	case cleaned == "", cleaned == ".", cleaned == "/":
		return "", fmt.Errorf("runtime: archive entry %q has an empty name", name)
	case path.IsAbs(cleaned):
		return "", fmt.Errorf("runtime: archive entry %q is an absolute path", name)
	case cleaned == ".." || strings.HasPrefix(cleaned, "../"):
		return "", fmt.Errorf("runtime: archive entry %q escapes the extraction root", name)
	}
	return cleaned, nil
}

// isWithin reports whether target stays inside base.
func isWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func writeArchiveFile(target string, reader io.Reader, header *tar.Header, remaining int64) (int64, error) {
	mode := os.FileMode(header.Mode).Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, fmt.Errorf("runtime: create %s: %w", filepath.Dir(target), err)
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, fmt.Errorf("runtime: create %s: %w", target, err)
	}

	limit := remaining
	if limit <= 0 {
		limit = 0
	}
	written, copyErr := io.Copy(out, io.LimitReader(reader, limit+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(target)
		return written, fmt.Errorf("runtime: write %s: %w", target, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(target)
		return written, fmt.Errorf("runtime: close %s: %w", target, closeErr)
	}
	if written > limit {
		_ = os.Remove(target)
		return written, fmt.Errorf("runtime: archive expands beyond %d bytes", maxExtractBytes)
	}
	if err := os.Chmod(target, mode); err != nil {
		return written, fmt.Errorf("runtime: chmod %s: %w", target, err)
	}
	return written, nil
}

func writeArchiveSymlink(target, linkname, dest string) error {
	if linkname == "" {
		return fmt.Errorf("runtime: archive symlink %s has no target", target)
	}
	if filepath.IsAbs(linkname) || strings.HasPrefix(linkname, "/") {
		return fmt.Errorf("runtime: archive symlink %q points outside %s", linkname, dest)
	}
	resolved := filepath.Clean(filepath.Join(filepath.Dir(target), filepath.FromSlash(linkname)))
	if !isWithin(dest, resolved) {
		return fmt.Errorf("runtime: archive symlink %q points outside %s", linkname, dest)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("runtime: create %s: %w", filepath.Dir(target), err)
	}
	_ = os.Remove(target)
	if err := os.Symlink(linkname, target); err != nil {
		return fmt.Errorf("runtime: symlink %s: %w", target, err)
	}
	return nil
}
