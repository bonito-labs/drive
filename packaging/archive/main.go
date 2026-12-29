// Archive packs files into a tar.gz or zip whose bytes depend only on the file
// contents, their names and the given time.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type file struct {
	name string
	mode int64
	data []byte
}

func main() {
	out := flag.String("out", "", "archive to write, ending in .tar.gz or .zip")
	epoch := flag.Int64("epoch", 0, "modification time of every entry, in Unix seconds")
	flag.Parse()
	if err := run(*out, time.Unix(*epoch, 0).UTC(), flag.Args()); err != nil {
		fmt.Fprintf(os.Stderr, "archive: %v\n", err)
		os.Exit(1)
	}
}

func run(out string, when time.Time, paths []string) error {
	if out == "" || len(paths) == 0 {
		return fmt.Errorf("usage: archive -out FILE -epoch SECONDS FILE...")
	}
	var files []file
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		name := filepath.Base(p)
		mode := int64(0o644)
		if name == "bonito" || strings.HasSuffix(name, ".exe") {
			mode = 0o755
		}
		files = append(files, file{name, mode, data})
	}
	slices.SortFunc(files, func(a, b file) int { return strings.Compare(a.name, b.name) })

	var buf bytes.Buffer
	var err error
	switch {
	case strings.HasSuffix(out, ".tar.gz"):
		err = writeTarGz(&buf, when, files)
	case strings.HasSuffix(out, ".zip"):
		err = writeZip(&buf, when, files)
	default:
		err = fmt.Errorf("%s: name must end in .tar.gz or .zip", out)
	}
	if err != nil {
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

func writeTarGz(w io.Writer, when time.Time, files []file) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(gz)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), ModTime: when, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(f.data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func writeZip(w io.Writer, when time.Time, files []file) error {
	// Zip cannot express a time before 1980.
	if first := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC); when.Before(first) {
		when = first
	}
	// The names are flat, and Windows normally ignores case when extracting.
	for i, f := range files {
		for _, prev := range files[:i] {
			if strings.EqualFold(prev.name, f.name) {
				return fmt.Errorf("duplicate ZIP names %q and %q", prev.name, f.name)
			}
		}
	}
	zw := zip.NewWriter(w)
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: when}
		h.SetMode(os.FileMode(f.mode))
		e, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := e.Write(f.data); err != nil {
			return err
		}
	}
	return zw.Close()
}
