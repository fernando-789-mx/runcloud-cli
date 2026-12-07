package specsync

import (
	"errors"
	"strings"
	"testing"
)

const page = "# List Servers\n\n## OpenAPI Specification\n\n```yaml\nopenapi: 3.0.1\npaths:\n  /servers:\n    get:\n      summary: List Servers\n```\n"

func TestExtractYAML(t *testing.T) {
	got, err := ExtractYAML([]byte(page))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(got), "openapi: 3.0.1\n") || !strings.HasSuffix(string(got), "summary: List Servers\n") {
		t.Fatalf("unexpected yaml:\n%s", got)
	}
}

func TestExtractYAMLRejectsChallengePage(t *testing.T) {
	_, err := ExtractYAML([]byte(`<!DOCTYPE html><html lang="en-US"><head><title>Just a moment...</title>`))
	if !errors.Is(err, ErrChallenge) {
		t.Fatalf("want ErrChallenge, got %v", err)
	}
}

func TestExtractYAMLRejectsPageWithoutSpec(t *testing.T) {
	for _, in := range []string{"# Title\n\nno code here", "```yaml\nfoo: bar\n```"} {
		if _, err := ExtractYAML([]byte(in)); !errors.Is(err, ErrNoYAML) {
			t.Errorf("%q: want ErrNoYAML, got %v", in, err)
		}
	}
}

func TestParseSidebar(t *testing.T) {
	html := `<nav><ul class="g-sidebar-item-list">
<li><a href="/docs/api/v3/doc-625011">Intro</a></li>
<li class="g-sidebar-item-category"><div to="" class="_sidebar-tree-node_x cursor-pointer" title="Servers"><span>Servers</span></div>
 <ul class="g-sidebar-item-list hidden">
  <li class="g-sidebar-item-category"><div class="_sidebar-tree-node_x" title="Manage"></div>
   <ul class="g-sidebar-item-list hidden">
    <li><a href="/docs/api/v3/api-1">List Servers</a></li>
    <li class="g-sidebar-item-category g-sidebar-item-link"><a href="">Tags &amp; Meta</a>
     <ul class="g-sidebar-item-list hidden"><li><a href="/docs/api/v3/api-2">Get Tags</a></li></ul></li>
   </ul></li>
  <li><a class="_sidebar-tree-node_x" title="Delete Server" data-discover="true" href="/docs/api/v3/api-3"><span>Delete Server</span><span>DELETE</span></a></li>
  <li><a href="/docs/api/v3/api-1">List Servers again</a></li>
 </ul></li>
</ul></nav>`
	got := ParseSidebar([]byte(html))
	want := []Entry{
		{"api-1", "List Servers", "Servers / Manage"},
		{"api-2", "Get Tags", "Servers / Manage / Tags & Meta"},
		{"api-3", "Delete Server", "Servers"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}
