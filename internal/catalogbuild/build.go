// Package catalogbuild joins the spec fragments with the hand-curated catalog.
// It runs at generate time only and is not linked into the CLI binary.
package catalogbuild

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
)

// Source is catalog/operations.yaml.
type Source struct {
	ConfirmTargets map[string]catalog.Confirm `yaml:"confirm_targets"`
	Operations     []Entry                    `yaml:"operations"`
	// Retired lists documented operations the live API no longer serves
	// (id -> why). They get no command.
	Retired map[string]string `yaml:"retired"`
}

// Entry is one hand-written catalog line.
type Entry struct {
	ID        string         `yaml:"id"`
	Command   []string       `yaml:"command"`
	Risk      string         `yaml:"risk"`
	Path      string         `yaml:"path"`
	Confirm   string         `yaml:"confirm"`
	FixedBody map[string]any `yaml:"fixed_body"`
	Also      []string       `yaml:"also"`
	// ExtraBody adds string body fields the API accepts but the published
	// spec does not list (name -> description).
	ExtraBody map[string]string `yaml:"extra_body"`
	List      bool              `yaml:"list"`
	Summary   string            `yaml:"summary"`
}

// ParseSource reads catalog/operations.yaml and rejects unknown keys, so a
// misspelled "risk" or "confirm" cannot be silently ignored.
func ParseSource(data []byte) (Source, error) {
	var src Source
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&src); err != nil {
		return src, fmt.Errorf("catalog: %w", err)
	}
	return src, nil
}

type fragment struct {
	Path, Method, Summary string
	Params                []fragParam
	Body                  *schema
}

type fragParam struct {
	Name        string `yaml:"name"`
	In          string `yaml:"in"`
	Description string `yaml:"description"`
	Required    bool   `yaml:"required"`
	Schema      schema `yaml:"schema"`
}

type schema struct {
	Ref         string             `yaml:"$ref"`
	Type        yaml.Node          `yaml:"type"`
	Description string             `yaml:"description"`
	Properties  map[string]*schema `yaml:"properties"`
	Required    []string           `yaml:"required"`
	Items       *schema            `yaml:"items"`
	Enum        []yaml.Node        `yaml:"enum"`
	Order       []string           `yaml:"x-apidog-orders"`
}

func (s *schema) typeName() string {
	if s == nil {
		return ""
	}
	switch s.Type.Kind {
	case yaml.ScalarNode:
		return s.Type.Value
	case yaml.SequenceNode:
		for _, n := range s.Type.Content {
			if n.Value != "null" {
				return n.Value
			}
		}
	}
	if len(s.Properties) > 0 {
		return "object"
	}
	return ""
}

func parseFragment(data []byte) (fragment, error) {
	var doc struct {
		Paths map[string]map[string]struct {
			Summary     string      `yaml:"summary"`
			Parameters  []fragParam `yaml:"parameters"`
			RequestBody struct {
				Content map[string]struct {
					Schema *schema `yaml:"schema"`
				} `yaml:"content"`
			} `yaml:"requestBody"`
		} `yaml:"paths"`
		Components struct {
			Schemas map[string]*schema `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fragment{}, err
	}
	if len(doc.Paths) != 1 {
		return fragment{}, fmt.Errorf("want exactly one path, found %d", len(doc.Paths))
	}
	var f fragment
	for p, methods := range doc.Paths {
		if len(methods) != 1 {
			return fragment{}, fmt.Errorf("want exactly one method on %s, found %d", p, len(methods))
		}
		f.Path = p
		for m, op := range methods {
			f.Method = strings.ToUpper(m)
			f.Summary = strings.Join(strings.Fields(op.Summary), " ")
			f.Params = op.Parameters
			// The API takes JSON everywhere; a few pages document the body as a form.
			for _, ct := range []string{"application/json", "multipart/form-data", "application/x-www-form-urlencoded"} {
				if c, ok := op.RequestBody.Content[ct]; ok && c.Schema != nil {
					f.Body = c.Schema
					break
				}
			}
		}
	}
	resolve := func(s *schema) *schema {
		for i := 0; s != nil && s.Ref != "" && i < 8; i++ {
			s = doc.Components.Schemas[strings.TrimPrefix(s.Ref, "#/components/schemas/")]
		}
		return s
	}
	f.Body = resolve(f.Body)
	if f.Body != nil {
		for k, v := range f.Body.Properties {
			f.Body.Properties[k] = resolve(v)
		}
	}
	return f, nil
}

// Build produces the compiled operations. fragments maps a doc id to its YAML.
// It returns every problem it finds rather than stopping at the first.
func Build(src Source, fragments map[string][]byte) ([]catalog.Operation, []error) {
	var (
		ops  []catalog.Operation
		errs []error
		used = map[string]bool{}
	)
	for _, e := range src.Operations {
		fail := func(format string, a ...any) {
			errs = append(errs, fmt.Errorf("%s (%s): %s", e.ID, strings.Join(e.Command, " "), fmt.Sprintf(format, a...)))
		}
		raw, ok := fragments[e.ID]
		if !ok {
			fail("no spec fragment with this id")
			continue
		}
		used[e.ID] = true
		f, err := parseFragment(raw)
		if err != nil {
			fail("fragment: %v", err)
			continue
		}
		if msg := samePath(e.Path, f.Path); msg != "" {
			fail("%s", msg)
		}
		for _, id := range e.Also {
			raw, ok := fragments[id]
			if !ok {
				fail("also: no spec fragment %s", id)
				continue
			}
			used[id] = true
			af, err := parseFragment(raw)
			if err != nil || af.Method != f.Method || samePath(e.Path, af.Path) != "" {
				fail("also: %s is not the same request", id)
			}
		}

		op := catalog.Operation{
			ID: e.ID, Also: e.Also, Command: e.Command, Risk: catalog.Risk(e.Risk),
			Method: f.Method, Path: e.Path, Summary: f.Summary,
			PathParams: catalog.ParamsOf(e.Path), FixedBody: e.FixedBody,
		}
		if e.Summary != "" {
			op.Summary = e.Summary
		}
		last := e.Command[len(e.Command)-1]
		op.List = f.Method == "GET" && (e.List || last == "list")
		if e.List && f.Method != "GET" {
			fail("list: true on a %s", f.Method)
		}

		switch {
		case e.Confirm == "":
		case strings.HasPrefix(e.Confirm, "param:"):
			op.Confirm = &catalog.Confirm{Param: strings.TrimPrefix(e.Confirm, "param:")}
		default:
			t, ok := src.ConfirmTargets[e.Confirm]
			if !ok {
				fail("unknown confirm target %q", e.Confirm)
				break
			}
			t.Target = e.Confirm
			op.Confirm = &t
		}

		taken := map[string]bool{}
		for _, p := range op.PathParams {
			taken[p] = true
		}
		flagFor := func(name, prefix string) string {
			flag := Kebab(name)
			if taken[flag] || catalog.ReservedFlags[flag] {
				flag = prefix + "-" + flag
			}
			taken[flag] = true
			return flag
		}

		if op.List {
			op.PerPageParam = "perPage"
		}
		for _, p := range f.Params {
			if p.In != "query" {
				continue
			}
			if op.List && (p.Name == "page" || p.Name == "perPage" || p.Name == "per_page") {
				if p.Name != "page" {
					op.PerPageParam = p.Name
				}
				continue
			}
			op.Query = append(op.Query, toParam(p.Name, &p.Schema, p.Description, p.Required, flagFor(p.Name, "query")))
		}

		if f.Body != nil {
			required := map[string]bool{}
			for _, r := range f.Body.Required {
				required[r] = true
			}
			for _, name := range propertyOrder(f.Body) {
				if _, fixed := e.FixedBody[name]; fixed {
					continue
				}
				s := f.Body.Properties[name]
				if s == nil {
					s = &schema{}
				}
				if f.Method == "GET" {
					// A body on a GET is a documentation slip; send the field as a query parameter.
					op.Query = append(op.Query, toParam(name, s, s.Description, required[name], flagFor(name, "query")))
					continue
				}
				op.Body = append(op.Body, toParam(name, s, s.Description, required[name], flagFor(name, "body")))
			}
		}
		extra := make([]string, 0, len(e.ExtraBody))
		for name := range e.ExtraBody {
			extra = append(extra, name)
		}
		sort.Strings(extra)
		for _, name := range extra {
			op.Body = append(op.Body, toParam(name, &schema{}, e.ExtraBody[name], false, flagFor(name, "body")))
		}
		ops = append(ops, op)
	}

	for id, why := range src.Retired {
		switch {
		case fragments[id] == nil:
			errs = append(errs, fmt.Errorf("%s: retired, but there is no such spec fragment", id))
		case used[id]:
			errs = append(errs, fmt.Errorf("%s: both retired and given a command", id))
		case strings.TrimSpace(why) == "":
			errs = append(errs, fmt.Errorf("%s: retired without a reason", id))
		}
		used[id] = true
	}
	var unused []string
	for id := range fragments {
		if !used[id] {
			unused = append(unused, id)
		}
	}
	sort.Strings(unused)
	for _, id := range unused {
		errs = append(errs, fmt.Errorf("%s: spec fragment has no catalog entry; add one with a command and a risk level", id))
	}

	errs = append(errs, catalog.Validate(ops)...)
	sort.SliceStable(ops, func(i, j int) bool { return ops[i].Name() < ops[j].Name() })
	return ops, errs
}

func toParam(name string, s *schema, desc string, required bool, flag string) catalog.Param {
	p := catalog.Param{
		Name: name, Flag: flag, Required: required,
		Description: strings.Join(strings.Fields(desc), " "),
	}
	switch t := s.typeName(); t {
	case "integer", "number", "boolean":
		p.Type = t
	case "array":
		p.Type = "json"
		switch s.Items.typeName() {
		case "string", "":
			p.Type = "array"
		case "integer", "number":
			p.Type = "intarray"
		}
	case "object":
		p.Type = "json"
	default:
		p.Type = "string"
	}
	for _, n := range s.Enum {
		p.Enum = append(p.Enum, n.Value)
	}
	return p
}

func propertyOrder(s *schema) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range s.Order {
		if _, ok := s.Properties[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	var rest []string
	for k := range s.Properties {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// samePath checks a canonical catalog path against the path a fragment
// documents. The docs write parameters with braces, without braces, or as
// example numbers, so only the shape and the literal segments are compared.
func samePath(canonical, documented string) string {
	documented = strings.TrimPrefix(documented, "/api/v3")
	c, d := strings.Split(canonical, "/"), strings.Split(documented, "/")
	if len(c) != len(d) {
		return fmt.Sprintf("path %q does not match the documented path %q", canonical, documented)
	}
	for i := range c {
		if strings.HasPrefix(c[i], "{") {
			continue
		}
		if c[i] != d[i] {
			return fmt.Sprintf("path segment %q does not match documented %q in %q", c[i], d[i], documented)
		}
	}
	return ""
}

// Kebab turns an API field name into a flag name: domainName -> domain-name,
// key_size -> key-size, advancedSSL -> advanced-ssl.
func Kebab(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i, c := range r {
		switch {
		case c == '_' || c == ' ' || c == '.':
			b.WriteByte('-')
			continue
		case unicode.IsUpper(c) && i > 0:
			prev := r[i-1]
			nextLower := i+1 < len(r) && unicode.IsLower(r[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteByte('-')
			}
		}
		b.WriteRune(unicode.ToLower(c))
	}
	return strings.Trim(b.String(), "-")
}

// RiskTable renders docs/risk-table.md: every command, grouped by risk, for
// the owner to review.
func RiskTable(ops []catalog.Operation) string {
	var b strings.Builder
	b.WriteString("# Risk table\n\nGenerated by `go generate ./...` from `catalog/operations.yaml`. Do not edit.\n\n")
	b.WriteString("Review every row, not only the destructive ones: an operation wrongly marked `write` skips the confirm and prompt gates.\n")
	for _, r := range []catalog.Risk{catalog.Destructive, catalog.Write, catalog.Read} {
		var rows []catalog.Operation
		for _, o := range ops {
			if o.Risk == r {
				rows = append(rows, o)
			}
		}
		fmt.Fprintf(&b, "\n## %s (%d)\n\n", r, len(rows))
		if r == catalog.Destructive {
			b.WriteString("| Command | Method | Path | Must confirm | Summary |\n|---|---|---|---|---|\n")
		} else {
			b.WriteString("| Command | Method | Path | Summary |\n|---|---|---|---|\n")
		}
		for _, o := range rows {
			sum := strings.ReplaceAll(o.Summary, "|", "\\|")
			if r == catalog.Destructive {
				fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s | %s |\n", o.Name(), o.Method, o.Path, confirmText(o.Confirm), sum)
			} else {
				fmt.Fprintf(&b, "| `%s` | %s | `%s` | %s |\n", o.Name(), o.Method, o.Path, sum)
			}
		}
	}
	return b.String()
}

func confirmText(c *catalog.Confirm) string {
	switch {
	case c == nil:
		return "MISSING"
	case c.Param != "":
		return "id of the " + c.Param
	default:
		return c.Field + " of the " + c.Target
	}
}
