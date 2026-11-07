// Package update checks published service packages and coordinates recoverable upgrades.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const Repository = "https://git.eehut.com/agentmate/agentmate_release"
const maxArchive = 64 << 20
const maxBinary = 128 << 20

type Release struct {
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	Archive  string `json:"archive"`
	SHA256   string `json:"sha256"`
	NotesURL string `json:"notes_url"`
}

type Releases interface {
	Latest(context.Context, string, string) (Release, error)
	Download(context.Context, Release, io.Writer) error
}

type RepositoryClient struct {
	Origin string
	Client *http.Client
}

func NewRepositoryClient() *RepositoryClient {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSHandshakeTimeout = 20 * time.Second
	return &RepositoryClient{Origin: "https://git.eehut.com", Client: &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || r.URL.Scheme != "https" || r.URL.Host != via[0].URL.Host {
			return fmt.Errorf("untrusted release redirect")
		}
		return nil
	}}}
}

func (c *RepositoryClient) get(ctx context.Context, path string, limit int64, dst io.Writer) error {
	r, err := http.NewRequestWithContext(ctx, "GET", c.Origin+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.Client.Do(r)
	if err != nil {
		return fmt.Errorf("fetch release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("release server returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("release response exceeds size limit")
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("read release: %w", err)
	}
	if n > limit {
		return fmt.Errorf("release response exceeds size limit")
	}
	return nil
}

func (c *RepositoryClient) json(ctx context.Context, path string, dst any) error {
	var b strings.Builder
	if err := c.get(ctx, path, 2<<20, &b); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(b.String()), dst); err != nil {
		return fmt.Errorf("decode release metadata: %w", err)
	}
	return nil
}

var stable = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
var commitPattern = regexp.MustCompile(`^[a-f0-9]{40,64}$`)
var hashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// CompareStable ignores build metadata, as required by semantic versioning.
func CompareStable(a, b string) (int, error) {
	if !stable.MatchString(a) || !stable.MatchString(b) {
		return 0, fmt.Errorf("stable semantic version required")
	}
	x, y := strings.Split(strings.Split(a, "+")[0], "."), strings.Split(strings.Split(b, "+")[0], ".")
	for i := range x {
		if len(x[i]) != len(y[i]) {
			if len(x[i]) < len(y[i]) {
				return -1, nil
			}
			return 1, nil
		}
		if x[i] < y[i] {
			return -1, nil
		}
		if x[i] > y[i] {
			return 1, nil
		}
	}
	return 0, nil
}

func archiveName(version, os, arch string) (string, error) {
	if !stable.MatchString(version) {
		return "", fmt.Errorf("invalid stable version")
	}
	if (os != "darwin" && os != "linux" && os != "windows") || (arch != "arm64" && arch != "amd64") {
		return "", fmt.Errorf("unsupported platform %s/%s", os, arch)
	}
	ext := ".tar.gz"
	if os == "windows" {
		ext = ".zip"
	}
	return "agentmate-v" + version + "-" + os + "-" + arch + ext, nil
}

func (c *RepositoryClient) Latest(ctx context.Context, os, arch string) (Release, error) {
	var branch struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	const api = "/api/v1/repos/agentmate/agentmate_release"
	if err := c.json(ctx, api+"/branches/main", &branch); err != nil {
		return Release{}, err
	}
	if !commitPattern.MatchString(branch.Commit.ID) {
		return Release{}, fmt.Errorf("invalid release commit")
	}
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := c.json(ctx, api+"/contents/service?ref="+branch.Commit.ID, &entries); err != nil {
		return Release{}, err
	}
	var versions []string
	for _, e := range entries {
		if e.Type == "dir" && strings.HasPrefix(e.Name, "v") && stable.MatchString(e.Name[1:]) {
			versions = append(versions, e.Name[1:])
		}
	}
	if len(versions) == 0 {
		return Release{}, fmt.Errorf("no stable service release published")
	}
	sort.Slice(versions, func(i, j int) bool {
		n, _ := CompareStable(versions[i], versions[j])
		if n == 0 {
			return versions[i] > versions[j]
		}
		return n > 0
	})
	v := versions[0]
	name, err := archiveName(v, os, arch)
	if err != nil {
		return Release{}, err
	}
	var assets []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Size int64  `json:"size"`
	}
	if err = c.json(ctx, api+"/contents/service/"+url.PathEscape("v"+v)+"?ref="+branch.Commit.ID, &assets); err != nil {
		return Release{}, err
	}
	found := false
	for _, a := range assets {
		if a.Name == name && a.Type == "file" && a.Size > 0 && a.Size <= maxArchive {
			found = true
		}
	}
	if !found {
		return Release{}, fmt.Errorf("release package unavailable for %s/%s", os, arch)
	}
	var sums strings.Builder
	if err = c.get(ctx, rawPath(branch.Commit.ID, v, "SHA256SUMS"), 64<<10, &sums); err != nil {
		return Release{}, err
	}
	hash := ""
	for _, line := range strings.Split(sums.String(), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			if hash != "" || !hashPattern.MatchString(f[0]) {
				return Release{}, fmt.Errorf("invalid or duplicate package checksum")
			}
			hash = f[0]
		}
	}
	if hash == "" {
		return Release{}, fmt.Errorf("package checksum missing")
	}
	return Release{Version: v, Commit: branch.Commit.ID, Archive: name, SHA256: hash, NotesURL: c.Origin + rawPath(branch.Commit.ID, v, "README.md")}, nil
}

func rawPath(commit, version, file string) string {
	return "/agentmate/agentmate_release/raw/commit/" + commit + "/service/" + url.PathEscape("v"+version) + "/" + url.PathEscape(file)
}
func (c *RepositoryClient) Download(ctx context.Context, r Release, dst io.Writer) error {
	if !commitPattern.MatchString(r.Commit) || !stable.MatchString(r.Version) || strings.ContainsAny(r.Archive, "/\\") {
		return fmt.Errorf("invalid pinned release")
	}
	return c.get(ctx, rawPath(r.Commit, r.Version, r.Archive), maxArchive, dst)
}
