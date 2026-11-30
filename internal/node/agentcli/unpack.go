package agentcli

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

const (
	// maxUnpackedBytes bounds a whole package unpacked, all its files together: Codex's is 504 MB (0.172.0).
	maxUnpackedBytes = 2 << 30
	// maxUnpackedFiles bounds how many files it has: Codex's has 43.
	maxUnpackedFiles = 20000
)

// unpackWhole writes every file and folder of a .tar.gz under target, keeping which may run; a link, a device or a
// name outside target is refused, as the tools' .zip is unpacked (agenttool's unpackDirectory).
func unpackWhole(archive, target string) error {
	in, err := os.Open(archive) //nolint:gosec // the node's own download
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // Read only.

	zipped, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("the release file is not a .tar.gz: %w", err)
	}

	var (
		total int64
		files int
	)

	for members := tar.NewReader(zipped); ; {
		header, err := members.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("reading the release file: %w", err)
		}

		name := path.Clean(strings.TrimPrefix(header.Name, "./"))
		if name == "." {
			continue
		}

		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
			return fmt.Errorf("the release file names %s, outside its folder", header.Name)
		}

		if files++; files > maxUnpackedFiles {
			return fmt.Errorf("the release file has more than %d files", maxUnpackedFiles)
		}

		out := filepath.Join(target, filepath.FromSlash(name))

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(out, 0o700); err != nil {
				return err
			}

			continue
		case tar.TypeReg:
		default:
			return fmt.Errorf("the release file has %s, which is not a file", header.Name)
		}

		perm := os.FileMode(0o600)
		if header.FileInfo().Mode().Perm()&0o111 != 0 {
			perm = 0o700
		}

		n, err := writeMember(members, out, perm, maxUnpackedBytes-total)
		if err != nil {
			return err
		}

		total += n
	}
}

func writeMember(in io.Reader, out string, perm os.FileMode, left int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return 0, err
	}

	file, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm) //nolint:gosec // under target
	if err != nil {
		return 0, err
	}

	n, err := io.Copy(file, io.LimitReader(in, left+1))

	if closeErr := file.Close(); err == nil {
		err = closeErr
	}

	if err == nil && n > left {
		err = fmt.Errorf("the release unpacks to over %d MB", maxUnpackedBytes>>20)
	}

	return n, err
}
