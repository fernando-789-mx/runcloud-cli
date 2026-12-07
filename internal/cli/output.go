package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"text/tabwriter"
)

// print writes an API reply in the selected output format. A reply that is not
// JSON is written as it came.
func (a *app) print(data []byte) error {
	switch a.output {
	case "json", "":
		var buf bytes.Buffer
		if json.Indent(&buf, bytes.TrimSpace(data), "", "  ") != nil {
			_, err := a.env.Stdout.Write(append(bytes.TrimRight(data, "\n"), '\n'))
			return err
		}
		buf.WriteByte('\n')
		_, err := a.env.Stdout.Write(buf.Bytes())
		return err
	case "table":
		var v any
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if dec.Decode(&v) != nil {
			_, err := a.env.Stdout.Write(append(bytes.TrimRight(data, "\n"), '\n'))
			return err
		}
		if obj, ok := v.(map[string]any); ok {
			if inner, has := obj["data"]; has {
				v = inner
			}
		}
		switch t := v.(type) {
		case []any:
			rows := make([]map[string]any, 0, len(t))
			for _, item := range t {
				if m, ok := item.(map[string]any); ok {
					rows = append(rows, m)
				} else {
					rows = append(rows, map[string]any{"value": item})
				}
			}
			return a.table(rows, nil)
		case map[string]any:
			rows := make([]map[string]any, 0, len(t))
			for _, k := range sortedKeys(t) {
				rows = append(rows, map[string]any{"field": k, "value": t[k]})
			}
			return a.table(rows, []string{"field", "value"})
		}
		_, err := fmt.Fprintln(a.env.Stdout, cell(v))
		return err
	}
	return usageErr("--output must be json or table")
}

// table prints rows as aligned columns. With no columns given it shows every
// scalar field found, with id and name first.
func (a *app) table(rows []map[string]any, cols []string) error {
	if cols == nil {
		seen := map[string]bool{}
		for _, r := range rows {
			for k, v := range r {
				switch v.(type) {
				case map[string]any, []any:
				default:
					seen[k] = true
				}
			}
		}
		for _, first := range []string{"id", "name", "label", "username"} {
			if seen[first] {
				cols = append(cols, first)
				delete(seen, first)
			}
		}
		rest := make([]string, 0, len(seen))
		for k := range seen {
			rest = append(rest, k)
		}
		sort.Strings(rest)
		cols = append(cols, rest...)
	}
	w := tabwriter.NewWriter(a.env.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, strings.ToUpper(strings.Join(cols, "\t")))
	for _, r := range rows {
		cells := make([]string, len(cols))
		for i, c := range cols {
			cells[i] = cell(r[c])
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	return w.Flush()
}

func cell(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.NewReplacer("\t", " ", "\n", " ").Replace(t)
	case map[string]any, []any:
		b, _ := json.Marshal(t)
		return string(b)
	}
	return fmt.Sprint(v)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
