package catalogbuild

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
)

func loadRepo(t *testing.T) (Source, map[string][]byte) {
	t.Helper()
	data, err := os.ReadFile("../../catalog/operations.yaml")
	if err != nil {
		t.Fatal(err)
	}
	src, err := ParseSource(data)
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("../../spec/fragments/api-*.yaml")
	if len(files) < 200 {
		t.Fatalf("only %d spec fragments found", len(files))
	}
	frags := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		frags[strings.TrimSuffix(filepath.Base(f), ".yaml")] = b
	}
	return src, frags
}

// The shipped catalog must classify every documented endpoint and break no rule.
func TestRepositoryCatalogIsComplete(t *testing.T) {
	src, frags := loadRepo(t)
	ops, errs := Build(src, frags)
	for _, e := range errs {
		t.Error(e)
	}
	covered := 0
	for _, o := range ops {
		covered += 1 + len(o.Also)
	}
	covered += len(src.Retired)
	if covered != len(frags) {
		t.Errorf("catalog covers %d doc pages (retired ones included), spec has %d", covered, len(frags))
	}
}

// The JSON compiled into the binary must be what the sources produce today.
func TestEmbeddedCatalogIsUpToDate(t *testing.T) {
	src, frags := loadRepo(t)
	ops, _ := Build(src, frags)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(ops); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../catalog/operations.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, buf.Bytes()) {
		t.Fatal("internal/catalog/operations.json is out of date; run go generate ./...")
	}
	table, _ := os.ReadFile("../../docs/risk-table.md")
	if string(table) != RiskTable(ops) {
		t.Fatal("docs/risk-table.md is out of date; run go generate ./...")
	}
}

const fragGet = "paths:\n  /things/thingId:\n    get:\n      summary: Get thing\n      parameters:\n        - {name: search, in: query, schema: {type: string}}\n        - {name: accept, in: header, schema: {type: string}}\n"
const fragDelete = "paths:\n  /things/thingId:\n    delete:\n      summary: Delete thing\n"
const fragPost = `paths:
  /things:
    post:
      summary: Create thing
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/Thing'
components:
  schemas:
    Thing:
      type: object
      required: [name]
      x-apidog-orders: [name, domainName, server, tags, ids, settings, kind]
      properties:
        name: {type: string, description: "the  name"}
        domainName: {type: string}
        server: {type: integer}
        tags: {type: array, items: {type: string}}
        ids: {type: array, items: {type: integer}}
        settings: {type: object, properties: {a: {type: string}}}
        kind: {type: string, enum: [a, b]}
`

func build(t *testing.T, yamlSrc string, frags map[string]string) ([]catalog.Operation, []error) {
	t.Helper()
	src, err := ParseSource([]byte(yamlSrc))
	if err != nil {
		t.Fatal(err)
	}
	raw := map[string][]byte{}
	for k, v := range frags {
		raw[k] = []byte(v)
	}
	return Build(src, raw)
}

func wantErr(t *testing.T, errs []error, substr string) {
	t.Helper()
	for _, e := range errs {
		if strings.Contains(e.Error(), substr) {
			return
		}
	}
	t.Errorf("want an error containing %q, got %v", substr, errs)
}

func TestBuildDerivesFlagsFromFragment(t *testing.T) {
	ops, errs := build(t, `
operations:
  - {id: api-1, command: [thing, create], risk: write, path: "/things", fixed_body: {kind: a}}
  - {id: api-2, command: [thing, get], risk: read, path: "/things/{thing}"}
`, map[string]string{"api-1": fragPost, "api-2": fragGet})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	create := ops[0]
	if create.Method != "POST" || create.Summary != "Create thing" {
		t.Fatalf("unexpected op: %+v", create)
	}
	want := []catalog.Param{
		{Name: "name", Flag: "name", Type: "string", Required: true, Description: "the name"},
		{Name: "domainName", Flag: "domain-name", Type: "string"},
		{Name: "server", Flag: "server", Type: "integer"},
		{Name: "tags", Flag: "tags", Type: "array"},
		{Name: "ids", Flag: "ids", Type: "intarray"},
		{Name: "settings", Flag: "settings", Type: "json"},
	}
	if len(create.Body) != len(want) {
		t.Fatalf("body params: got %+v", create.Body)
	}
	for i, w := range want {
		g := create.Body[i]
		if g.Name != w.Name || g.Flag != w.Flag || g.Type != w.Type || g.Required != w.Required || g.Description != w.Description {
			t.Errorf("param %d: got %+v, want %+v", i, g, w)
		}
	}
	get := ops[1]
	if len(get.PathParams) != 1 || get.PathParams[0] != "thing" {
		t.Errorf("path params: %v", get.PathParams)
	}
	if len(get.Query) != 1 || get.Query[0].Name != "search" {
		t.Errorf("query should hold only the query parameter, got %+v", get.Query)
	}
}

func TestBuildRenamesCollidingFlags(t *testing.T) {
	frag := "paths:\n  /servers/serverId/x:\n    post:\n      summary: X\n      requestBody:\n        content:\n          application/json:\n            schema:\n              type: object\n              properties:\n                server: {type: integer}\n                confirm: {type: string}\n"
	ops, errs := build(t, `
operations:
  - {id: api-1, command: [x], risk: write, path: "/servers/{server}/x"}
`, map[string]string{"api-1": frag})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	flags := map[string]bool{}
	for _, p := range ops[0].Body {
		flags[p.Flag] = true
	}
	if !flags["body-server"] || !flags["body-confirm"] {
		t.Errorf("colliding flags were not renamed: %v", flags)
	}
}

func TestBuildRejectsBrokenCatalogs(t *testing.T) {
	frags := map[string]string{"api-1": fragPost, "api-2": fragGet, "api-3": fragDelete}
	targets := "confirm_targets:\n  thing: {lookup: \"/things/{thing}\", field: name}\n  other: {lookup: \"/others/{other}\", field: name}\n"
	base := `
  - {id: api-1, command: [thing, create], risk: write, path: "/things"}
  - {id: api-2, command: [thing, get], risk: read, path: "/things/{thing}"}
`
	cases := []struct{ name, del, want string }{
		{"unclassified fragment", ``, "api-3: spec fragment has no catalog entry"},
		{"destructive without confirm", `  - {id: api-3, command: [thing, delete], risk: destructive, path: "/things/{thing}"}`, "destructive without confirm"},
		{"delete marked write", `  - {id: api-3, command: [thing, delete], risk: write, path: "/things/{thing}"}`, "DELETE must be destructive"},
		{"unknown risk", `  - {id: api-3, command: [thing, delete], risk: danger, confirm: thing, path: "/things/{thing}"}`, "unknown risk"},
		{"unknown confirm target", `  - {id: api-3, command: [thing, delete], risk: destructive, confirm: nope, path: "/things/{thing}"}`, "unknown confirm target"},
		{"confirm lookup needs absent param", `  - {id: api-3, command: [thing, delete], risk: destructive, confirm: other, path: "/things/{thing}"}`, "confirm lookup needs {other}"},
		{"confirm param absent", `  - {id: api-3, command: [thing, delete], risk: destructive, confirm: "param:zzz", path: "/things/{thing}"}`, "confirm param"},
		{"duplicate command", `  - {id: api-3, command: [thing, get], risk: destructive, confirm: thing, path: "/things/{thing}"}`, "command path already used"},
		{"path does not match docs", `  - {id: api-3, command: [thing, delete], risk: destructive, confirm: thing, path: "/stuff/{thing}"}`, "does not match documented"},
		{"path shape differs", `  - {id: api-3, command: [thing, delete], risk: destructive, confirm: thing, path: "/things/{thing}/extra"}`, "does not match the documented path"},
		{"command is also a group", `  - {id: api-3, command: [thing, get, now], risk: destructive, confirm: thing, path: "/things/{thing}"}`, "both a command and a group"},
		{"entry without fragment", "  - {id: api-3, command: [thing, delete], risk: destructive, confirm: thing, path: \"/things/{thing}\"}\n  - {id: api-9, command: [ghost], risk: read, path: \"/ghost\"}", "no spec fragment"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, errs := build(t, targets+"operations:"+base+c.del+"\n", frags)
			wantErr(t, errs, c.want)
		})
	}

	t.Run("read on a POST", func(t *testing.T) {
		_, errs := build(t, "operations:\n  - {id: api-1, command: [thing, create], risk: read, path: \"/things\"}\n", map[string]string{"api-1": fragPost})
		wantErr(t, errs, "POST cannot be read")
	})
	t.Run("write on a GET", func(t *testing.T) {
		_, errs := build(t, "operations:\n  - {id: api-2, command: [thing, get], risk: write, path: \"/things/{thing}\"}\n", map[string]string{"api-2": fragGet})
		wantErr(t, errs, "GET must be read")
	})
}

func TestParseSourceRejectsUnknownKeys(t *testing.T) {
	if _, err := ParseSource([]byte("operations:\n  - {id: api-1, command: [x], rsik: read, path: \"/x\"}\n")); err == nil {
		t.Fatal("a misspelled key must be an error")
	}
}

func TestSamePathToleratesDocQuirks(t *testing.T) {
	ok := [][2]string{
		{"/servers/{server}/webapps/{webapp}", "/servers/serverId/webapps/webAppId"},
		{"/backups/{backup}/snapshots/{snapshot}/restore", "/backups/113/snapshots/6/restore"},
		{"/servers/{server}/settings/scheduled-maintenance", "/servers/{serverId/settings/scheduled-maintenance"},
		{"/settings/wordpress/canvas/{canvas}", "/api/v3/settings/wordpress/canvas/{id}"},
	}
	for _, c := range ok {
		if msg := samePath(c[0], c[1]); msg != "" {
			t.Errorf("%s vs %s: %s", c[0], c[1], msg)
		}
	}
	if samePath("/servers/{server}/databases", "/servers/serverId/databaseusers") == "" {
		t.Error("different literal segments must not match")
	}
}

func TestKebab(t *testing.T) {
	for in, want := range map[string]string{
		"domainName": "domain-name", "key_size": "key-size", "advancedSSL": "advanced-ssl",
		"autoSSL": "auto-ssl", "name": "name", "webApplicationId": "web-application-id",
		"server_ids": "server-ids", "SSLMode": "ssl-mode", "http2": "http2",
	} {
		if got := Kebab(in); got != want {
			t.Errorf("Kebab(%q) = %q, want %q", in, got, want)
		}
	}
}
