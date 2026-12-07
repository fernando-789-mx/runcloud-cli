package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
	"github.com/fernando-789-mx/runcloud-cli/internal/client"
	"github.com/fernando-789-mx/runcloud-cli/internal/config"
	"github.com/fernando-789-mx/runcloud-cli/internal/policy"
)

const maxPerPage = 40

func (a *app) addOperations(root *cobra.Command) {
	groups := map[string]*cobra.Command{}
	for _, op := range a.ops {
		parent := group(root, groups, op.Command[:len(op.Command)-1])
		parent.AddCommand(a.opCommand(op))
	}
}

func (a *app) opCommand(op catalog.Operation) *cobra.Command {
	long := fmt.Sprintf("%s\n\nRisk:   %s\nCalls:  %s %s\nDocs:   https://runcloud.io/docs/api/v3/%s",
		op.Summary, op.Risk, op.Method, op.Path, op.ID)
	if op.Confirm != nil && op.Risk == catalog.Destructive {
		long += "\n\nDestructive. Requires --confirm with the " + confirmWhat(op.Confirm) + "."
	}
	cmd := &cobra.Command{
		Use:   op.Command[len(op.Command)-1],
		Short: fmt.Sprintf("[%s] %s", op.Risk, op.Summary),
		Long:  long,
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return a.runOp(cmd, op) },
	}
	f := cmd.Flags()
	f.SortFlags = false
	for _, p := range op.PathParams {
		f.String(p, "", p+" id (required)")
		_ = cmd.MarkFlagRequired(p)
	}
	addParams := func(params []catalog.Param) {
		for _, p := range params {
			desc := p.Description
			if desc == "" {
				desc = p.Name
			}
			if len(p.Enum) > 0 {
				desc += " (one of: " + strings.Join(p.Enum, ", ") + ")"
			}
			if p.Required {
				desc += " (required)"
			}
			switch p.Type {
			case "integer":
				f.Int64(p.Flag, 0, desc)
			case "number":
				f.Float64(p.Flag, 0, desc)
			case "boolean":
				f.Bool(p.Flag, false, desc)
			case "array", "intarray":
				f.StringSlice(p.Flag, nil, desc+" (repeat or comma-separate)")
			case "json":
				f.String(p.Flag, "", desc+" (JSON)")
			default:
				f.String(p.Flag, "", desc)
			}
		}
	}
	addParams(op.Query)
	addParams(op.Body)
	if op.List {
		f.Int("page", 0, "page number")
		f.Int("per-page", 0, fmt.Sprintf("items per page (maximum %d)", maxPerPage))
		f.Bool("all", false, "fetch every page")
	}
	if op.Risk != catalog.Read {
		f.String("body", "", "request body as JSON: inline, @file, or - for stdin; flags override its fields")
		f.Bool("dry-run", false, "show the request that would be sent, and send nothing")
	}
	if policy.NeedsConfirm(op) {
		f.String("confirm", "", "the "+confirmWhat(op.Confirm)+"; must match exactly")
	}
	return cmd
}

func confirmWhat(c *catalog.Confirm) string {
	if c.Param != "" {
		return c.Param + " id, repeated"
	}
	return c.Field + " of the " + c.Target
}

func (a *app) runOp(cmd *cobra.Command, op catalog.Operation) error {
	cfg, err := a.config()
	if err != nil {
		return err
	}
	flagRisk, err := a.flagRisk()
	if err != nil {
		return err
	}
	f := cmd.Flags()

	values := map[string]string{}
	for _, p := range op.PathParams {
		v, _ := f.GetString(p)
		if err := checkPathValue(p, v); err != nil {
			return err
		}
		values[p] = v
	}
	query, err := collectQuery(cmd, op)
	if err != nil {
		return err
	}
	body, err := a.collectBody(cmd, op)
	if err != nil {
		return err
	}

	req := policy.Request{Op: op, Server: values["server"], BodyServers: append(bodyServers(body), queryServers(query)...), Cfg: cfg, FlagMaxRisk: flagRisk}
	if r := policy.Check(req); r != nil {
		return refused(r)
	}

	path := expand(op.Path, values)
	var payload any
	if len(body) > 0 {
		payload = body
	}

	if dry, _ := f.GetBool("dry-run"); dry {
		return a.dryRun(cfg, op, req, path, query, payload)
	}

	c, err := a.client(cfg)
	if err != nil {
		return err
	}
	ctx := cmd.Context()

	if policy.NeedsConfirm(op) {
		given, _ := f.GetString("confirm")
		if given == "" {
			return refused(&policy.Refusal{Reason: "confirm", Message: fmt.Sprintf(
				"%q is destructive and needs --confirm with the %s.", op.Name(), confirmWhat(op.Confirm))})
		}
		want := values[op.Confirm.Param]
		if op.Confirm.Param == "" {
			resp, err := c.Do(ctx, http.MethodGet, expand(op.Confirm.Lookup, values), nil, nil)
			if err != nil {
				return fromAPI(err)
			}
			var ok bool
			if want, ok = fieldOf(resp.Body, op.Confirm.Field); !ok {
				return refused(&policy.Refusal{Reason: "confirm", Message: fmt.Sprintf(
					"could not read the %s to check --confirm, so nothing was changed.", confirmWhat(op.Confirm))})
			}
		}
		if given != want {
			return refused(&policy.Refusal{Reason: "confirm", Message: fmt.Sprintf(
				"--confirm does not match the %s, so nothing was changed. Check that the ids point at the resource you mean.",
				confirmWhat(op.Confirm))})
		}
	}
	if policy.NeedsPrompt(req) {
		if err := a.prompt(op.Name(), op.Method, c.URL(path, query)); err != nil {
			return err
		}
	}

	var out []byte
	if all, _ := f.GetBool("all"); op.List && all {
		out, err = c.ListAll(ctx, path, query, op.PerPageParam, maxPerPage)
	} else {
		var resp *client.Response
		if resp, err = c.Do(ctx, op.Method, path, query, payload); err == nil {
			out = resp.Body
			if len(bytes.TrimSpace(out)) == 0 {
				out, _ = json.Marshal(map[string]any{"ok": true, "status": resp.Status})
			}
		}
	}
	if err != nil {
		return fromAPI(err)
	}
	return a.print(out)
}

// prompt asks a person at a terminal to approve a destructive command.
func (a *app) prompt(name, method, target string) error {
	if !a.env.IsTTY() {
		return refused(&policy.Refusal{Reason: "prompt", Message: fmt.Sprintf(
			"%q is destructive and needs a person to approve it at an interactive terminal; none is attached, so nothing was changed. "+
				"Ask the user to run it themselves.", name)})
	}
	fmt.Fprintf(a.env.Stderr, "DESTRUCTIVE: %s\n  %s %s\nType \"yes\" to continue: ", name, method, target)
	line, _ := bufio.NewReader(a.env.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != "yes" {
		return refused(&policy.Refusal{Reason: "prompt", Message: "not approved; nothing was changed."})
	}
	return nil
}

func (a *app) dryRun(cfg config.Config, op catalog.Operation, req policy.Request, path string, query url.Values, payload any) error {
	u := cfg.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	out := map[string]any{
		"dryRun":  true,
		"sent":    false,
		"command": op.Name(),
		"risk":    op.Risk,
		"request": map[string]any{
			"method":  op.Method,
			"url":     u,
			"headers": map[string]string{"Authorization": "Bearer ***", "Accept": "application/json"},
			"body":    payload,
		},
	}
	if policy.NeedsConfirm(op) {
		out["needsConfirm"] = confirmWhat(op.Confirm)
	}
	if policy.NeedsPrompt(req) {
		out["needsInteractiveApproval"] = true
	}
	b, _ := json.Marshal(out)
	return a.print(b)
}

// validID is the only shape a path id may have. Anything else (a slash, a
// percent sign, a semicolon) could make the server route the request to a
// different endpoint than the command names, even after escaping.
var validID = regexp.MustCompile(`^[A-Za-z0-9_:-][A-Za-z0-9_.:-]*$`)

// checkPathValue rejects values that could change which resource a path names.
func checkPathValue(name, v string) error {
	if v == "" {
		return usageErr("--%s must not be empty", name)
	}
	if !validID.MatchString(v) || strings.Contains(v, "..") {
		return usageErr("--%s: %q is not a valid id (letters, digits, - _ . : only)", name, v)
	}
	return nil
}

// checkBody rejects "_method", a field some frameworks read to override the
// HTTP method. Sending it could turn a write into a delete on the server.
func checkBody(body map[string]any) error {
	for k := range body {
		if strings.EqualFold(k, "_method") {
			return usageErr("the request body must not contain %q", k)
		}
	}
	return nil
}

func expand(tmpl string, values map[string]string) string {
	for k, v := range values {
		tmpl = strings.ReplaceAll(tmpl, "{"+k+"}", url.PathEscape(v))
	}
	return tmpl
}

func collectQuery(cmd *cobra.Command, op catalog.Operation) (url.Values, error) {
	f := cmd.Flags()
	q := url.Values{}
	for _, p := range op.Query {
		if !f.Changed(p.Flag) {
			continue
		}
		v, err := flagValue(cmd, p)
		if err != nil {
			return nil, err
		}
		switch t := v.(type) {
		case []any:
			for _, item := range t {
				q.Add(p.Name+"[]", fmt.Sprint(item))
			}
		case string:
			q.Set(p.Name, t)
		default:
			b, _ := json.Marshal(t)
			q.Set(p.Name, string(b))
		}
	}
	if !op.List {
		return q, nil
	}
	page, _ := f.GetInt("page")
	perPage, _ := f.GetInt("per-page")
	all, _ := f.GetBool("all")
	switch {
	case perPage < 0 || perPage > maxPerPage:
		return nil, usageErr("--per-page must be between 1 and %d", maxPerPage)
	case page < 0:
		return nil, usageErr("--page must be 1 or more")
	case all && (page > 0 || perPage > 0):
		return nil, usageErr("--all cannot be combined with --page or --per-page")
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if perPage > 0 {
		q.Set(op.PerPageParam, strconv.Itoa(perPage))
	}
	return q, nil
}

func (a *app) collectBody(cmd *cobra.Command, op catalog.Operation) (map[string]any, error) {
	body := map[string]any{}
	if op.Risk == catalog.Read {
		return body, nil
	}
	f := cmd.Flags()
	if raw, _ := f.GetString("body"); raw != "" {
		data, err := a.readBodyArg(raw)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil || body == nil {
			return nil, usageErr("--body must be a JSON object")
		}
		if dec.More() {
			return nil, usageErr("--body must be a single JSON object")
		}
	}
	for _, p := range op.Body {
		if !f.Changed(p.Flag) {
			continue
		}
		v, err := flagValue(cmd, p)
		if err != nil {
			return nil, err
		}
		body[p.Name] = v
	}
	for k, v := range op.FixedBody {
		body[k] = v
	}
	return body, checkBody(body)
}

func (a *app) readBodyArg(raw string) ([]byte, error) {
	switch {
	case raw == "-":
		data, err := io.ReadAll(io.LimitReader(a.env.Stdin, 16<<20))
		if err != nil {
			return nil, usageErr("--body: reading stdin: %v", err)
		}
		return data, nil
	case strings.HasPrefix(raw, "@"):
		data, err := os.ReadFile(raw[1:])
		if err != nil {
			return nil, usageErr("--body: %v", err)
		}
		return data, nil
	}
	return []byte(raw), nil
}

func flagValue(cmd *cobra.Command, p catalog.Param) (any, error) {
	f := cmd.Flags()
	switch p.Type {
	case "integer":
		return f.GetInt64(p.Flag)
	case "number":
		return f.GetFloat64(p.Flag)
	case "boolean":
		return f.GetBool(p.Flag)
	case "array", "intarray":
		items, _ := f.GetStringSlice(p.Flag)
		out := make([]any, len(items))
		for i, s := range items {
			out[i] = s
			if p.Type == "intarray" {
				n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
				if err != nil {
					return nil, usageErr("--%s: %q is not a whole number", p.Flag, s)
				}
				out[i] = n
			}
		}
		return out, nil
	case "json":
		s, _ := f.GetString(p.Flag)
		var v any
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return nil, usageErr("--%s must be valid JSON", p.Flag)
		}
		return v, nil
	}
	s, _ := f.GetString(p.Flag)
	if len(p.Enum) > 0 {
		ok := false
		for _, e := range p.Enum {
			ok = ok || e == s
		}
		if !ok {
			return nil, usageErr("--%s must be one of: %s", p.Flag, strings.Join(p.Enum, ", "))
		}
	}
	return s, nil
}

// serverBodyFields are request-body fields that name a server. Under a server
// allowlist they are checked too, so a command scoped to an allowed server
// cannot reach into another one (clone, restore, patch).
var serverBodyFields = []string{"serverId", "server_id", "serverDestinationId", "server_ids", "serverIds"}

func bodyServers(body map[string]any) []string {
	var out []string
	for _, k := range serverBodyFields {
		switch v := body[k].(type) {
		case nil:
		case []any:
			for _, item := range v {
				out = append(out, idString(item))
			}
		default:
			out = append(out, idString(v))
		}
	}
	return out
}

// queryServers returns server ids named in query parameters, so a filter such
// as "backup list --server-id 99" is held to the allowlist too.
func queryServers(q url.Values) []string {
	var out []string
	for _, k := range serverBodyFields {
		for _, suffix := range []string{"", "[]"} {
			for _, v := range q[k+suffix] {
				out = append(out, strings.TrimSpace(v))
			}
		}
	}
	return out
}

func idString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// fieldOf reads a top-level field of a JSON object, also looking inside a
// "data" wrapper. It returns false when the field is missing or not a scalar.
func fieldOf(data []byte, field string) (string, bool) {
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&obj) != nil {
		return "", false
	}
	v, ok := obj[field]
	if !ok {
		if inner, isObj := obj["data"].(map[string]any); isObj {
			v, ok = inner[field]
		}
	}
	if !ok {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, t != ""
	case json.Number:
		return t.String(), true
	}
	return "", false
}
