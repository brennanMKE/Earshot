package mlx

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"earshot/internal/download"
)

// runtime.json pins what the worker needs: first Python itself, then the wheels.
// All of them are for macOS 14 or later on Apple silicon.
//
//go:embed runtime.json
var runtimeJSON []byte

const RuntimeMinimumMacOS = 14

// A Runtime is a Python with the packages that the worker needs.
type Runtime struct {
	ID       string // changes with every change of the assets
	Python   download.Asset
	Packages []download.Asset
}

func PinnedRuntime() Runtime {
	var assets []download.Asset
	if err := json.Unmarshal(runtimeJSON, &assets); err != nil {
		panic(err) // it is part of this program
	}
	hash := sha256.Sum256(runtimeJSON)
	return Runtime{hex.EncodeToString(hash[:])[:12], assets[0], assets[1:]}
}

// RuntimePython is where the interpreter is in an unpacked runtime.
func RuntimePython(dir string) string { return filepath.Join(dir, "python", "bin", "python3") }

// Unpack makes the runtime from downloaded archives. Nothing in them is run.
// The folder gets its name only when it is complete.
func (r Runtime) Unpack(archive func(download.Asset) string, dir string) error {
	partial := dir + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	if err := os.MkdirAll(partial, 0o700); err != nil {
		return err
	}
	if err := unpackTar(archive(r.Python), partial); err != nil {
		return fmt.Errorf("%s: %w", r.Python.Name, err)
	}
	site := filepath.Join(partial, "python", "lib", "python3.12", "site-packages")
	for _, wheel := range r.Packages {
		if err := unpackWheel(archive(wheel), site); err != nil {
			return fmt.Errorf("%s: %w", wheel.Name, err)
		}
	}
	syscall.Sync() // so that a power cut cannot leave a complete name on incomplete files
	return os.Rename(partial, dir)
}

// inside refuses names that lead out of the folder.
func inside(dir, name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("unsafe path %q in an archive", name)
	}
	return filepath.Join(dir, name), nil
}

func unpackTar(archive, dir string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	for reader := tar.NewReader(unzipped); ; {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		path, err := inside(dir, header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(path, 0o755)
		case tar.TypeReg:
			err = writeFile(path, reader, header.FileInfo().Mode())
		case tar.TypeSymlink:
			if filepath.IsAbs(header.Linkname) {
				return fmt.Errorf("unsafe link %q in an archive", header.Name)
			}
			if _, err := inside(dir, filepath.Join(filepath.Dir(header.Name), header.Linkname)); err != nil {
				return err
			}
			if err = os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
				err = os.Symlink(header.Linkname, path)
			}
		case tar.TypeXGlobalHeader:
		default:
			err = fmt.Errorf("unexpected entry %q in an archive", header.Name)
		}
		if err != nil {
			return err
		}
	}
}

func unpackWheel(archive, dir string) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	for _, entry := range reader.File {
		path, err := inside(dir, entry.Name)
		if err != nil {
			return err
		}
		if strings.HasSuffix(entry.Name, "/") {
			continue
		}
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("unexpected entry %q in an archive", entry.Name)
		}
		source, err := entry.Open()
		if err != nil {
			return err
		}
		err = writeFile(path, source, entry.Mode())
		source.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func writeFile(path string, source io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644|mode&0o111)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, source); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
