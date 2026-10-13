package firmware

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"v2.9", "v2.10", -1}, {"v10.0", "v2.100", 1}, {"v2.1", "v2.1", 0}, {"v1.4", "v2.1", -1}} {
		got, err := Compare(tc.a, tc.b)
		if err != nil || got != tc.want {
			t.Fatal(tc, got, err)
		}
	}
	for _, v := range []string{"2.1", "v2.1-rc", "v02.1", "v2.01", "v2.1.0", "v2.1/../x", "v999999999999999999999999999999.1"} {
		if ValidVersion(v) {
			t.Fatal("accepted", v)
		}
	}
	for _, m := range []string{"../AGM-C3", "AGM/C3", "", strings.Repeat("a", 33), ".."} {
		if ValidModel(m) {
			t.Fatal("accepted", m)
		}
	}
}

func TestPinnedFirmwareRepository(t *testing.T) {
	image := []byte(strings.Repeat("firmware", 100))
	commit := strings.Repeat("a", 40)
	filename := "agentmate-AGM-C3-v2.10.bin"
	digest := fmt.Sprintf("%x", sha256.Sum256(image))
	for _, mode := range []string{"valid", "missing-asset", "bad-hash", "duplicate-hash", "truncated", "oversized", "corrupt", "no-model", "bad-commit", "upstream"} {
		t.Run(mode, func(t *testing.T) {
			seen := []string{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = append(seen, r.URL.String())
				switch r.URL.Path {
				case repositoryAPI + "/branches/main":
					if mode == "upstream" {
						w.WriteHeader(503)
						return
					}
					id := commit
					if mode == "bad-commit" {
						id = "../bad"
					}
					fmt.Fprintf(w, `{"commit":{"id":%q}}`, id)
				case repositoryAPI + "/contents/device/AGM-C3":
					if mode == "no-model" {
						http.NotFound(w, r)
						return
					}
					if r.URL.Query().Get("ref") != commit {
						t.Error("unpinned version index")
					}
					io.WriteString(w, `[{"name":"v2.9","type":"dir"},{"name":"v2.10","type":"dir"},{"name":"v99.0-rc","type":"dir"},{"name":"v100.0","type":"file"},{"name":"v99.0.0","type":"dir"}]`)
				case repositoryAPI + "/contents/device/AGM-C3/v2.10":
					if r.URL.Query().Get("ref") != commit {
						t.Error("unpinned assets")
					}
					name := filename
					if mode == "missing-asset" {
						name = "merged.bin"
					}
					fmt.Fprintf(w, `[{"name":%q,"type":"file","size":%d}]`, name, len(image))
				default:
					pinned := Release{Model: "AGM-C3", Version: "v2.10", Commit: commit}
					switch r.URL.Path {
					case rawPath(pinned, "SHA256SUMS"):
						hash := digest
						if mode == "bad-hash" {
							hash = "invalid"
						}
						fmt.Fprintf(w, "%s  %s\n", hash, filename)
						if mode == "duplicate-hash" {
							fmt.Fprintf(w, "%s *%s\n", hash, filename)
						}
					case rawPath(pinned, filename):
						data := image
						if mode == "truncated" {
							data = image[:len(image)-1]
						}
						if mode == "oversized" {
							data = append(append([]byte(nil), image...), 1)
						}
						if mode == "corrupt" {
							data = append([]byte(nil), image...)
							data[0] ^= 1
						}
						w.Write(data)
					default:
						t.Error("unexpected firmware request", r.URL.String())
						http.NotFound(w, r)
					}
				}
			}))
			defer srv.Close()
			client := &RepositoryClient{Origin: srv.URL, Client: srv.Client()}
			r, err := client.Latest(context.Background(), "AGM-C3")
			metadataBad := mode == "missing-asset" || mode == "bad-hash" || mode == "duplicate-hash" || mode == "no-model" || mode == "bad-commit" || mode == "upstream"
			if (err != nil) != metadataBad {
				t.Fatalf("%+v %v", r, err)
			}
			if err != nil {
				return
			}
			if r.Version != "v2.10" || r.Filename != filename || r.SHA256 != digest || r.Size != len(image) {
				t.Fatal(r)
			}
			progress := 0
			data, err := client.Download(context.Background(), r, func(n int) { progress = n })
			downloadBad := mode == "truncated" || mode == "oversized" || mode == "corrupt"
			if (err != nil) != downloadBad {
				t.Fatal(err)
			}
			if err == nil && (string(data) != string(image) || progress != len(image)) {
				t.Fatal("bad downloaded bytes/progress")
			}
			if len(seen) < 4 {
				t.Fatal("missing repository requests")
			}
		})
	}
}

func TestFirmwareRequestLimitsRedirectsAndCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("too large")) }))
	defer srv.Close()
	c := &RepositoryClient{Origin: srv.URL, Client: srv.Client()}
	if err := c.get(context.Background(), "/", 3, io.Discard); err == nil {
		t.Fatal("ignored response limit")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Latest(ctx, "AGM-C3"); err == nil {
		t.Fatal("ignored cancellation")
	}
	real := NewRepositoryClient()
	first, _ := http.NewRequest("GET", "https://git.eehut.com/a", nil)
	for _, url := range []string{"https://evil.example/a", "http://git.eehut.com/a", "https://user:pass@git.eehut.com/a"} {
		request, _ := http.NewRequest("GET", url, nil)
		if real.Client.CheckRedirect(request, []*http.Request{first}) == nil {
			t.Fatal("unsafe redirect", url)
		}
	}
	if _, err := c.Download(context.Background(), Release{Model: "AGM-C3", Version: "v2.1", Commit: strings.Repeat("a", 40), Filename: "../image.bin", SHA256: strings.Repeat("a", 64), Size: 1000}, nil); err == nil {
		t.Fatal("unsafe pinned asset")
	}
}

func TestLiveFirmwareRelease(t *testing.T) {
	if os.Getenv("AGENTMATE_FIRMWARE_LIVE") != "1" {
		t.Skip("set AGENTMATE_FIRMWARE_LIVE=1 for read-only release and download verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), DownloadTimeout)
	defer cancel()
	c := NewRepositoryClient()
	r, err := c.Latest(ctx, "AGM-C3")
	if err != nil {
		t.Fatal(err)
	}
	image, err := c.Download(ctx, r, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("verified published firmware: model=%s version=%s bytes=%d", r.Model, r.Version, len(image))
}
