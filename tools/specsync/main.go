// Command specsync refreshes spec/fragments from the RunCloud API docs.
//
// It is run by a maintainer, not in CI. Review its diff: that diff is what
// RunCloud changed. New ids need an entry in catalog/operations.yaml.
//
//	go run ./tools/specsync              # fetch from the docs site
//	go run ./tools/specsync -from-dir d  # read already-downloaded api-*.md files and sidebar.html
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fernando-789-mx/runcloud-cli/internal/specsync"
)

const (
	docsBase  = "https://runcloud.io/docs/api/v3/"
	indexPage = "doc-625011"
	userAgent = "Mozilla/5.0 (compatible; runcloud-cli-specsync)"
)

func main() {
	fromDir := flag.String("from-dir", "", "read sidebar.html and api-*.md from this directory instead of the network")
	outDir := flag.String("out", "spec", "output directory")
	pause := flag.Duration("pause", 1500*time.Millisecond, "pause between requests")
	flag.Parse()

	if err := run(*fromDir, *outDir, *pause); err != nil {
		fmt.Fprintln(os.Stderr, "specsync:", err)
		os.Exit(1)
	}
}

func run(fromDir, outDir string, pause time.Duration) error {
	get := func(name string) ([]byte, error) { return fetch(docsBase+name, pause) }
	sidebarName, mdName := indexPage, func(id string) string { return id + ".md" }
	if fromDir != "" {
		get = func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(fromDir, name)) }
		sidebarName = "sidebar.html"
	}

	page, err := get(sidebarName)
	if err != nil {
		return fmt.Errorf("sidebar: %w", err)
	}
	entries := specsync.ParseSidebar(page)
	if len(entries) == 0 {
		return errors.New("sidebar: no endpoint pages found; the docs layout may have changed")
	}

	fragDir := filepath.Join(outDir, "fragments")
	if err := os.MkdirAll(fragDir, 0o755); err != nil {
		return err
	}
	old := existing(fragDir)

	var index strings.Builder
	for i, e := range entries {
		md, err := get(mdName(e.ID))
		if err != nil {
			return fmt.Errorf("%s: %w", e.ID, err)
		}
		y, err := specsync.ExtractYAML(md)
		if err != nil {
			return fmt.Errorf("%s: %w", e.ID, err)
		}
		if err := os.WriteFile(filepath.Join(fragDir, e.ID+".yaml"), y, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(&index, "%s\t%s\t%s\n", e.ID, e.Group, e.Title)
		if !old[e.ID] {
			fmt.Printf("new: %s  %s / %s\n", e.ID, e.Group, e.Title)
		}
		delete(old, e.ID)
		if fromDir == "" {
			fmt.Fprintf(os.Stderr, "\r%d/%d", i+1, len(entries))
		}
	}
	if fromDir == "" {
		fmt.Fprintln(os.Stderr)
	}

	var gone []string
	for id := range old {
		gone = append(gone, id)
	}
	sort.Strings(gone)
	for _, id := range gone {
		fmt.Printf("removed from docs: %s (fragment deleted)\n", id)
		if err := os.Remove(filepath.Join(fragDir, id+".yaml")); err != nil {
			return err
		}
	}
	fmt.Printf("%d fragments\n", len(entries))
	return os.WriteFile(filepath.Join(outDir, "index.tsv"), []byte(index.String()), 0o644)
}

func existing(dir string) map[string]bool {
	out := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(dir, "api-*.yaml"))
	for _, f := range files {
		out[strings.TrimSuffix(filepath.Base(f), ".yaml")] = true
	}
	return out
}

// fetch gets one docs page politely: one request at a time, a pause after each,
// and a growing wait when the host answers with a challenge page or an error.
// It never tries to get around the challenge.
func fetch(url string, pause time.Duration) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*attempt) * 4 * time.Second)
		}
		body, err := fetchOnce(url)
		time.Sleep(pause)
		if err == nil {
			return body, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func fetchOnce(url string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	if strings.HasSuffix(url, ".md") {
		if _, err := specsync.ExtractYAML(body); err != nil {
			return nil, err
		}
	}
	return body, nil
}
