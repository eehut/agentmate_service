package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

func fileHash(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func safeEntry(name string) bool {
	return name != "" && !strings.ContainsAny(name, "\\\x00") && !strings.HasPrefix(name, "/") && !strings.Contains(name, ":") && path.Clean(strings.TrimSuffix(name, "/")) == strings.TrimSuffix(name, "/") && name != ".." && !strings.HasPrefix(name, "../")
}

// Extract only the executable; installer scripts in the package are never executed.
func extract(archive, destination string, r Release, osName string) (result error) {
	hash, err := fileHash(archive)
	if err != nil {
		return err
	}
	if hash != r.SHA256 {
		return fmt.Errorf("package SHA256 mismatch")
	}
	ext := ".tar.gz"
	binary := "agentmate"
	if osName == "windows" {
		ext = ".zip"
		binary += ".exe"
	}
	want := strings.TrimSuffix(r.Archive, ext) + "/" + binary
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return err
	}
	defer func() {
		out.Close()
		if result != nil {
			os.Remove(destination)
		}
	}()
	found := false
	var total int64
	entries := 0
	consume := func(name string, size int64, regular, directory bool, rd io.Reader) error {
		entries++
		if entries > 4096 {
			return fmt.Errorf("too many archive entries")
		}
		if !safeEntry(name) || (!regular && !directory) {
			return fmt.Errorf("unsafe archive entry")
		}
		if size < 0 || size > maxBinary {
			return fmt.Errorf("archive entry exceeds size limit")
		}
		total += size
		if total > 2*maxBinary {
			return fmt.Errorf("expanded archive exceeds size limit")
		}
		if name != want {
			return nil
		}
		if !regular || found || size == 0 {
			return fmt.Errorf("invalid or duplicate executable")
		}
		found = true
		n, e := io.Copy(out, io.LimitReader(rd, maxBinary+1))
		if e != nil {
			return e
		}
		if n != size || n > maxBinary {
			return fmt.Errorf("invalid executable size")
		}
		return nil
	}
	if osName == "windows" {
		z, e := zip.OpenReader(archive)
		if e != nil {
			return e
		}
		defer z.Close()
		for _, f := range z.File {
			if f.UncompressedSize64 > maxBinary {
				return fmt.Errorf("archive entry exceeds size limit")
			}
			rd, e := f.Open()
			if e != nil {
				return e
			}
			e = consume(f.Name, int64(f.UncompressedSize64), f.Mode().IsRegular(), f.FileInfo().IsDir(), rd)
			closeErr := rd.Close()
			if e != nil {
				return e
			}
			if closeErr != nil {
				return closeErr
			}
		}
	} else {
		f, e := os.Open(archive)
		if e != nil {
			return e
		}
		defer f.Close()
		gz, e := gzip.NewReader(f)
		if e != nil {
			return e
		}
		defer gz.Close()
		limited := &io.LimitedReader{R: gz, N: 2*maxBinary + 1}
		tr := tar.NewReader(limited)
		for {
			h, e := tr.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				return e
			}
			if e = consume(h.Name, h.Size, h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeRegA, h.Typeflag == tar.TypeDir, tr); e != nil {
				return e
			}
		}
		// Read through the gzip footer so corruption after the tar terminator is rejected.
		if _, e = io.Copy(io.Discard, limited); e != nil {
			return e
		}
		if limited.N <= 0 {
			return fmt.Errorf("expanded archive exceeds size limit")
		}
	}
	if !found {
		return fmt.Errorf("package executable missing")
	}
	return out.Sync()
}
