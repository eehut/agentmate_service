// Package firmware reads model-specific application releases from the public repository.
package firmware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

const MaxImageBytes = 4 << 20
const DownloadTimeout = 5 * time.Minute
const repositoryAPI = "/api/v1/repos/agentmate/agentmate_release"

var ErrNoRelease = errors.New("no stable firmware release published for device model")
var modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,31}$`)
var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var commitPattern = regexp.MustCompile(`^[a-f0-9]{40,64}$`)
var checksumPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func ValidModel(model string) bool {
	return modelPattern.MatchString(model) && model != "." && model != ".."
}
func ValidVersion(v string) bool { return len(v) < 32 && versionPattern.MatchString(v) }

func Compare(a, b string) (int, error) {
	if !ValidVersion(a) || !ValidVersion(b) {
		return 0, errors.New("firmware version must be v<major>.<minor>")
	}
	x, y := strings.Split(a[1:], "."), strings.Split(b[1:], ".")
	for i := range x {
		if len(x[i]) < len(y[i]) {
			return -1, nil
		}
		if len(x[i]) > len(y[i]) {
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

type Release struct {
	Model    string `json:"model"`
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
	Size     int    `json:"size"`
	NotesURL string `json:"notes_url"`
}

type Releases interface {
	Latest(context.Context, string) (Release, error)
	Download(context.Context, Release, func(int)) ([]byte, error)
}

type RepositoryClient struct {
	Origin string
	Client *http.Client
}

func NewRepositoryClient() *RepositoryClient {
	return &RepositoryClient{Origin: "https://git.eehut.com", Client: &http.Client{Timeout: DownloadTimeout, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 || r.URL.Scheme != "https" || r.URL.Host != via[0].URL.Host || r.URL.User != nil {
			return errors.New("untrusted firmware redirect")
		}
		return nil
	}}}
}

func (c *RepositoryClient) get(ctx context.Context, path string, limit int, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Origin+path, nil)
	if err != nil {
		return err
	}
	response, err := c.Client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch firmware release: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == 404 {
		return ErrNoRelease
	}
	if response.StatusCode != 200 {
		return fmt.Errorf("firmware server returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > int64(limit) {
		return errors.New("firmware response exceeds size limit")
	}
	n, err := io.Copy(dst, io.LimitReader(response.Body, int64(limit)+1))
	if err != nil {
		return fmt.Errorf("read firmware release: %w", err)
	}
	if n > int64(limit) {
		return errors.New("firmware response exceeds size limit")
	}
	return nil
}

func (c *RepositoryClient) json(ctx context.Context, path string, dst any) error {
	var b bytes.Buffer
	if err := c.get(ctx, path, 2<<20, &b); err != nil {
		return err
	}
	if err := json.Unmarshal(b.Bytes(), dst); err != nil {
		return fmt.Errorf("decode firmware metadata: %w", err)
	}
	return nil
}

func rawPath(r Release, file string) string {
	return "/agentmate/agentmate_release/raw/commit/" + r.Commit + "/device/" + url.PathEscape(r.Model) + "/" + url.PathEscape(r.Version) + "/" + url.PathEscape(file)
}

func (c *RepositoryClient) Latest(ctx context.Context, model string) (Release, error) {
	if !ValidModel(model) {
		return Release{}, errors.New("invalid device model")
	}
	var branch struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	if err := c.json(ctx, repositoryAPI+"/branches/main", &branch); err != nil {
		return Release{}, err
	}
	if !commitPattern.MatchString(branch.Commit.ID) {
		return Release{}, errors.New("invalid firmware release commit")
	}
	var versions []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	modelPath := repositoryAPI + "/contents/device/" + url.PathEscape(model)
	ref := "?ref=" + branch.Commit.ID
	if err := c.json(ctx, modelPath+ref, &versions); err != nil {
		return Release{}, err
	}
	var candidates []string
	for _, entry := range versions {
		if entry.Type == "dir" && ValidVersion(entry.Name) {
			candidates = append(candidates, entry.Name)
		}
	}
	if len(candidates) == 0 {
		return Release{}, ErrNoRelease
	}
	sort.Slice(candidates, func(i, j int) bool { cmp, _ := Compare(candidates[i], candidates[j]); return cmp > 0 })
	r := Release{Model: model, Version: candidates[0], Commit: branch.Commit.ID}
	r.Filename = "agentmate-" + model + "-" + r.Version + ".bin"
	var assets []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Size int    `json:"size"`
	}
	if err := c.json(ctx, modelPath+"/"+url.PathEscape(r.Version)+ref, &assets); err != nil {
		return Release{}, err
	}
	for _, asset := range assets {
		if asset.Type == "file" && asset.Name == r.Filename && asset.Size >= 288 && asset.Size <= MaxImageBytes {
			if r.Size != 0 {
				return Release{}, errors.New("duplicate firmware application asset")
			}
			r.Size = asset.Size
		}
	}
	if r.Size == 0 {
		return Release{}, errors.New("firmware application asset unavailable")
	}
	var sums bytes.Buffer
	if err := c.get(ctx, rawPath(r, "SHA256SUMS"), 64<<10, &sums); err != nil {
		return Release{}, err
	}
	for _, line := range strings.Split(sums.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == r.Filename {
			if r.SHA256 != "" || !checksumPattern.MatchString(fields[0]) {
				return Release{}, errors.New("invalid or duplicate firmware checksum")
			}
			r.SHA256 = fields[0]
		}
	}
	if r.SHA256 == "" {
		return Release{}, errors.New("firmware checksum missing")
	}
	r.NotesURL = c.Origin + rawPath(r, "README.md")
	return r, nil
}

type progressWriter struct {
	dst      *bytes.Buffer
	progress func(int)
}

func (w progressWriter) Write(data []byte) (int, error) {
	n, err := w.dst.Write(data)
	if w.progress != nil {
		w.progress(w.dst.Len())
	}
	return n, err
}

func (c *RepositoryClient) Download(ctx context.Context, r Release, progress func(int)) ([]byte, error) {
	if !ValidModel(r.Model) || !ValidVersion(r.Version) || !commitPattern.MatchString(r.Commit) || !checksumPattern.MatchString(r.SHA256) || r.Filename != "agentmate-"+r.Model+"-"+r.Version+".bin" || r.Size < 288 || r.Size > MaxImageBytes {
		return nil, errors.New("invalid pinned firmware release")
	}
	var b bytes.Buffer
	if err := c.get(ctx, rawPath(r, r.Filename), r.Size, progressWriter{&b, progress}); err != nil {
		return nil, err
	}
	if b.Len() != r.Size {
		return nil, errors.New("downloaded firmware size mismatch")
	}
	if fmt.Sprintf("%x", sha256.Sum256(b.Bytes())) != r.SHA256 {
		return nil, errors.New("downloaded firmware checksum mismatch")
	}
	return b.Bytes(), nil
}
