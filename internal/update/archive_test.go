package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type archiveEntry struct {
	name, body string
	kind       byte
	size       int64
}

func tarBytes(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tr := tar.NewWriter(gz)
	for _, e := range entries {
		kind := e.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		size := int64(len(e.body))
		if e.size != 0 {
			size = e.size
		}
		if err := tr.WriteHeader(&tar.Header{Name: e.name, Size: size, Typeflag: kind, Mode: 0700, Linkname: "elsewhere"}); err != nil {
			t.Fatal(err)
		}
		if e.body != "" {
			if _, err := tr.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func releaseBytes(t *testing.T, data []byte, name string) (string, Release) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "archive")
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	return p, Release{Version: "1.0.0", Archive: name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
}
func TestArchiveExtraction(t *testing.T) {
	name := "agentmate-v1.0.0-linux-amd64.tar.gz"
	want := "agentmate-v1.0.0-linux-amd64/agentmate"
	for _, tc := range []struct {
		name    string
		entries []archiveEntry
		bad     bool
	}{{"valid", []archiveEntry{{name: want, body: "binary"}, {name: "agentmate-v1.0.0-linux-amd64/install.sh", body: "untrusted script"}}, false}, {"missing", []archiveEntry{{name: "README", body: "x"}}, true}, {"duplicate", []archiveEntry{{name: want, body: "x"}, {name: want, body: "y"}}, true}, {"traversal", []archiveEntry{{name: "../agentmate", body: "x"}}, true}, {"absolute", []archiveEntry{{name: "/agentmate", body: "x"}}, true}, {"symlink", []archiveEntry{{name: want, kind: tar.TypeSymlink}}, true}, {"hardlink", []archiveEntry{{name: want, kind: tar.TypeLink}}, true}} {
		t.Run(tc.name, func(t *testing.T) {
			p, r := releaseBytes(t, tarBytes(t, tc.entries), name)
			dest := filepath.Join(t.TempDir(), "candidate")
			err := extract(p, dest, r, "linux")
			if (err != nil) != tc.bad {
				t.Fatalf("error=%v", err)
			}
			if !tc.bad {
				b, _ := os.ReadFile(dest)
				if string(b) != "binary" {
					t.Fatal(string(b))
				}
			} else if _, e := os.Stat(dest); !os.IsNotExist(e) {
				t.Fatal("failed candidate retained")
			}
		})
	}
	p, r := releaseBytes(t, tarBytes(t, []archiveEntry{{name: want, body: "x"}}), name)
	r.SHA256 = "bad"
	if err := extract(p, filepath.Join(t.TempDir(), "candidate"), r, "linux"); err == nil {
		t.Fatal("checksum mismatch accepted")
	}
}
func TestZipExtraction(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("agentmate-v1.0.0-windows-arm64/agentmate.exe")
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("exe"))
	z.Close()
	p, r := releaseBytes(t, b.Bytes(), "agentmate-v1.0.0-windows-arm64.zip")
	dest := filepath.Join(t.TempDir(), "candidate")
	if err = extract(p, dest, r, "windows"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(dest)
	if string(got) != "exe" {
		t.Fatal(string(got))
	}
}

func TestOversizedExecutableHeader(t *testing.T) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tr := tar.NewWriter(gz)
	name := "agentmate-v1.0.0-linux-amd64/agentmate"
	if err := tr.WriteHeader(&tar.Header{Name: name, Size: maxBinary + 1, Typeflag: tar.TypeReg, Mode: 0700}); err != nil {
		t.Fatal(err)
	}
	// A declared oversized entry must be rejected before its body is consumed.
	gz.Close()
	p, r := releaseBytes(t, b.Bytes(), "agentmate-v1.0.0-linux-amd64.tar.gz")
	if err := extract(p, filepath.Join(t.TempDir(), "candidate"), r, "linux"); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatal(err)
	}
}
func TestZipSymlinkAndDuplicate(t *testing.T) {
	for _, link := range []bool{false, true} {
		t.Run(fmt.Sprint(link), func(t *testing.T) {
			var b bytes.Buffer
			z := zip.NewWriter(&b)
			name := "agentmate-v1.0.0-windows-amd64/agentmate.exe"
			if link {
				h := &zip.FileHeader{Name: name}
				h.SetMode(os.ModeSymlink | 0600)
				w, e := z.CreateHeader(h)
				if e != nil {
					t.Fatal(e)
				}
				w.Write([]byte("elsewhere"))
			} else {
				for i := 0; i < 2; i++ {
					w, e := z.Create(name)
					if e != nil {
						t.Fatal(e)
					}
					w.Write([]byte("exe"))
				}
			}
			z.Close()
			p, r := releaseBytes(t, b.Bytes(), "agentmate-v1.0.0-windows-amd64.zip")
			if err := extract(p, filepath.Join(t.TempDir(), "candidate"), r, "windows"); err == nil {
				t.Fatal("unsafe zip accepted")
			}
		})
	}
}
