package mlx

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestUnpackRefusesUnsafeArchives(t *testing.T) {
	for name, header := range map[string]tar.Header{
		"parent":        {Name: "../x", Typeflag: tar.TypeReg},
		"absolute":      {Name: "/x", Typeflag: tar.TypeReg},
		"absolute link": {Name: "x", Linkname: "/etc", Typeflag: tar.TypeSymlink},
		"parent link":   {Name: "a/x", Linkname: "../../y", Typeflag: tar.TypeSymlink},
		"hard link":     {Name: "x", Linkname: "y", Typeflag: tar.TypeLink},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "archive")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zipped := gzip.NewWriter(file)
		tarred := tar.NewWriter(zipped)
		if err := tarred.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		tarred.Close()
		zipped.Close()
		file.Close()
		if err := unpackTar(path, filepath.Join(dir, "in")); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "wheel")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	wheel := zip.NewWriter(file)
	if _, err := wheel.Create("../x"); err != nil {
		t.Fatal(err)
	}
	wheel.Close()
	file.Close()
	if err := unpackWheel(path, filepath.Join(dir, "in")); err == nil {
		t.Error("a wheel with a parent path was accepted")
	}
}
