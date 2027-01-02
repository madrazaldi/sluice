// Package update asks GitHub whether there is a newer release. It never
// installs anything.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/madrazaldi/sluice/internal/version"
)

// Release is a published version.
type Release struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

const (
	latest = "https://api.github.com/repos/madrazaldi/sluice/releases/latest"
	pages  = "https://github.com/madrazaldi/sluice/releases/"
)

// Check returns the latest release if it is newer than current, or nil.
func Check(ctx context.Context, current string) (*Release, error) { return check(ctx, latest, current) }

func check(ctx context.Context, url, current string) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "sluice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil // nothing was released yet
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %s", resp.Status)
	}
	var r struct {
		Tag string `json:"tag_name"`
		URL string `json:"html_url"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return nil, err
	}
	if !version.Newer(r.Tag, current) {
		return nil, nil
	}
	if !strings.HasPrefix(r.URL, pages) { // it will be opened in a browser
		r.URL = pages
	}
	return &Release{Version: strings.TrimPrefix(r.Tag, "v"), URL: r.URL}, nil
}
