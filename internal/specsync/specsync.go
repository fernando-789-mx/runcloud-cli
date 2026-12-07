// Package specsync extracts the RunCloud API description from its public docs.
//
// RunCloud publishes no single OpenAPI file. Each endpoint page has a markdown
// twin holding a one-operation OpenAPI document, and the docs sidebar lists
// every page id.
package specsync

import (
	"bytes"
	"errors"
	"html"
	"regexp"
	"strings"
)

// Entry is one endpoint page listed in the docs sidebar.
type Entry struct {
	ID    string // for example "api-8617075"
	Title string
	Group string // sidebar folders joined with " / "
}

// ErrChallenge means the docs host answered with a bot challenge page instead
// of the document. The caller should slow down and retry.
var ErrChallenge = errors.New("docs host returned a challenge page instead of the document")

// ErrNoYAML means the markdown has no fenced yaml block.
var ErrNoYAML = errors.New("no yaml block found in markdown")

var yamlBlock = regexp.MustCompile("(?s)```yaml\\s*\\n(.*?)\\n```")

// ExtractYAML returns the first fenced yaml block of an endpoint's markdown page.
func ExtractYAML(markdown []byte) ([]byte, error) {
	head := markdown
	if len(head) > 512 {
		head = head[:512]
	}
	if bytes.Contains(bytes.ToLower(head), []byte("<!doctype html")) || bytes.Contains(head, []byte("<html")) {
		return nil, ErrChallenge
	}
	m := yamlBlock.FindSubmatch(markdown)
	if m == nil {
		return nil, ErrNoYAML
	}
	out := bytes.TrimRight(m[1], " \t\r\n")
	if !bytes.Contains(out, []byte("openapi:")) {
		return nil, ErrNoYAML
	}
	return append(out, '\n'), nil
}

var (
	sidebarToken = regexp.MustCompile(`(?s)<ul class="g-sidebar-item-list[^"]*"[^>]*>|</ul>|<div[^>]*class="_sidebar-tree-node[^"]*"[^>]*title="([^"]*)"|<a\b([^>]*)>(.*?)</a>`)
	hrefAttr     = regexp.MustCompile(`\bhref="([^"]*)"`)
	titleAttr    = regexp.MustCompile(`\btitle="([^"]*)"`)
	anyTag       = regexp.MustCompile(`<[^>]+>`)
	pageID       = regexp.MustCompile(`(api-\d+)$`)
)

// ParseSidebar lists the endpoint pages found in the docs sidebar HTML, in
// document order, without duplicates.
func ParseSidebar(page []byte) []Entry {
	var (
		stack   []string
		pending string
		seen    = map[string]bool{}
		out     []Entry
	)
	for _, m := range sidebarToken.FindAllSubmatch(page, -1) {
		tok := string(m[0])
		switch {
		case strings.HasPrefix(tok, "<ul"):
			stack = append(stack, pending)
			pending = ""
		case tok == "</ul>":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case strings.HasPrefix(tok, "<div"):
			pending = clean(string(m[1]))
		case strings.HasPrefix(tok, "<a"):
			attrs := m[2]
			h := hrefAttr.FindSubmatch(attrs)
			if h == nil {
				continue
			}
			href, text := string(h[1]), clean(anyTag.ReplaceAllString(string(m[3]), ""))
			if t := titleAttr.FindSubmatch(attrs); t != nil {
				text = clean(string(t[1]))
			}
			if href == "" {
				pending = text
				continue
			}
			id := pageID.FindString(href)
			if id == "" || len(stack) == 0 || seen[id] {
				continue
			}
			seen[id] = true
			var groups []string
			for _, g := range stack {
				if g != "" {
					groups = append(groups, g)
				}
			}
			out = append(out, Entry{ID: id, Title: text, Group: strings.Join(groups, " / ")})
		}
	}
	return out
}

func clean(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}
