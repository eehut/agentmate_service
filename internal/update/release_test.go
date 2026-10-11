package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestStableComparison(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"0.9.0", "0.10.0", -1}, {"1.2.3+build", "1.2.3", 0}, {"10.0.0", "2.100.100", 1}, {"999999999999999999999.0.0", "2.0.0", 1}} {
		got, err := CompareStable(tc.a, tc.b)
		if err != nil || got != tc.want {
			t.Fatalf("%s/%s: %d %v", tc.a, tc.b, got, err)
		}
	}
	for _, v := range []string{"01.2.3", "1.2", "v1.2.3", "1.2.3-rc.1", "1.2.3+", "1.2.3/../"} {
		if _, err := CompareStable(v, "1.0.0"); err == nil {
			t.Fatal("accepted", v)
		}
	}
}
func TestPinnedRepository(t *testing.T) {
	commit := strings.Repeat("a", 40)
	checksum := strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, asset, sum string
		status           int
		wantErr          bool
	}{{"valid", "agentmate-v0.10.0-darwin-arm64.tar.gz", checksum, 200, false}, {"missing", "other", checksum, 200, true}, {"bad checksum", "agentmate-v0.10.0-darwin-arm64.tar.gz", "bad", 200, true}, {"upstream", "", checksum, 503, true}} {
		t.Run(tc.name, func(t *testing.T) {
			var seenDownload bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/repos/agentmate/agentmate_release/branches/main":
					if tc.status != 200 {
						w.WriteHeader(tc.status)
						return
					}
					fmt.Fprintf(w, `{"commit":{"id":%q}}`, commit)
				case "/api/v1/repos/agentmate/agentmate_release/contents/service":
					if r.URL.Query().Get("ref") != commit {
						t.Error("unpinned contents")
					}
					io.WriteString(w, `[{"name":"v0.9.0","type":"dir"},{"name":"v0.10.0","type":"dir"},{"name":"v9.0.0-rc.1","type":"dir"},{"name":"v99.0.0","type":"file"}]`)
				case "/api/v1/repos/agentmate/agentmate_release/contents/service/v0.10.0":
					if r.URL.Query().Get("ref") != commit {
						t.Error("unpinned assets")
					}
					fmt.Fprintf(w, `[{"name":%q,"type":"file","size":1024}]`, tc.asset)
				case rawPath(commit, "0.10.0", "SHA256SUMS"):
					fmt.Fprintf(w, "%s  agentmate-v0.10.0-darwin-arm64.tar.gz\n", tc.sum)
				case rawPath(commit, "0.10.0", "agentmate-v0.10.0-darwin-arm64.tar.gz"):
					seenDownload = true
					io.WriteString(w, "package")
				default:
					t.Errorf("unexpected path %s", r.URL.String())
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			c := &RepositoryClient{Origin: srv.URL, Client: srv.Client()}
			r, err := c.Latest(context.Background(), "darwin", "arm64")
			if (err != nil) != tc.wantErr {
				t.Fatalf("release=%+v error=%v", r, err)
			}
			if err == nil {
				if r.Version != "0.10.0" || r.SHA256 != checksum || r.Commit != commit {
					t.Fatal(r)
				}
				if err = c.Download(context.Background(), r, io.Discard); err != nil || !seenDownload {
					t.Fatal(err)
				}
			}
		})
	}
}
func TestRepositoryResponseLimitAndRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "too large") }))
	defer srv.Close()
	c := &RepositoryClient{Origin: srv.URL, Client: srv.Client()}
	if err := c.get(context.Background(), "/", 3, io.Discard); err == nil {
		t.Fatal("size limit ignored")
	}
	real := NewRepositoryClient()
	a, _ := http.NewRequest("GET", "https://git.eehut.com/a", nil)
	b, _ := http.NewRequest("GET", "https://other.example/a", nil)
	if real.Client.CheckRedirect(b, []*http.Request{a}) == nil {
		t.Fatal("cross-origin redirect accepted")
	}
	b, _ = http.NewRequest("GET", "http://git.eehut.com/a", nil)
	if real.Client.CheckRedirect(b, []*http.Request{a}) == nil {
		t.Fatal("HTTPS downgrade accepted")
	}
}

func TestLivePublicReleaseRepository(t *testing.T) {
	if os.Getenv("AGENTMATE_UPDATE_LIVE") != "1" {
		t.Skip("set AGENTMATE_UPDATE_LIVE=1 for read-only public repository check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	r, err := NewRepositoryClient().Latest(ctx, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("latest stable service: %s (%s)", r.Version, r.Archive)
	var b bytes.Buffer
	if err = NewRepositoryClient().Download(ctx, r, &b); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(b.Bytes())); got != r.SHA256 {
		t.Fatal("published package checksum mismatch")
	}
}
