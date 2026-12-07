package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
	"github.com/fernando-789-mx/runcloud-cli/internal/policy"
)

func (a *app) addBuiltins(root *cobra.Command) {
	root.AddCommand(a.pingCommand(), a.commandsCommand(), a.configCommand(), a.apiCommand())
}

func (a *app) pingCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ping",
		Short: "[read] Check that the API token works",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			c, err := a.client(cfg)
			if err != nil {
				return err
			}
			resp, err := c.Do(cmd.Context(), http.MethodGet, "/ping", nil, nil)
			if err != nil {
				return fromAPI(err)
			}
			return a.print(resp.Body)
		},
	}
}

type flagInfo struct {
	Flag        string   `json:"flag"`
	In          string   `json:"in"` // path, query, body
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
}

type commandInfo struct {
	Command  string       `json:"command"`
	Risk     catalog.Risk `json:"risk"`
	Allowed  bool         `json:"allowed"`
	Method   string       `json:"method"`
	Path     string       `json:"path"`
	Summary  string       `json:"summary"`
	Confirm  string       `json:"confirm,omitempty"`
	Paged    bool         `json:"paged,omitempty"`
	Flags    []flagInfo   `json:"flags"`
	DocsPage string       `json:"docs"`
}

func (a *app) commandsCommand() *cobra.Command {
	var risk string
	cmd := &cobra.Command{
		Use:   "commands [prefix...]",
		Short: "[read] List every command with its risk level and flags",
		Long: `List every API command with its risk level, whether this machine may run it,
and its flags. Optionally filter by a command prefix:

  runcloud commands webapp git
  runcloud commands --risk destructive`,
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			flagRisk, err := a.flagRisk()
			if err != nil {
				return err
			}
			var want catalog.Risk
			if risk != "" {
				if want, err = catalog.ParseRisk(risk); err != nil {
					return usageErr("--risk: %v", err)
				}
			}
			limit := policy.Effective(cfg, flagRisk)
			prefix := strings.Join(args, " ")
			list := []commandInfo{}
			for _, op := range a.ops {
				name := op.Name()
				if prefix != "" && name != prefix && !strings.HasPrefix(name, prefix+" ") {
					continue
				}
				if want != "" && op.Risk != want {
					continue
				}
				info := commandInfo{
					Command: name, Risk: op.Risk, Allowed: op.Risk.Level() <= limit.Level(),
					Method: op.Method, Path: op.Path, Summary: op.Summary, Paged: op.List,
					DocsPage: "https://runcloud.io/docs/api/v3/" + op.ID, Flags: []flagInfo{},
				}
				if policy.NeedsConfirm(op) {
					info.Confirm = confirmWhat(op.Confirm)
				}
				for _, p := range op.PathParams {
					info.Flags = append(info.Flags, flagInfo{Flag: "--" + p, In: "path", Type: "string", Required: true})
				}
				for _, p := range op.Query {
					info.Flags = append(info.Flags, flagInfo{"--" + p.Flag, "query", p.Type, p.Required, p.Description, p.Enum})
				}
				for _, p := range op.Body {
					info.Flags = append(info.Flags, flagInfo{"--" + p.Flag, "body", p.Type, p.Required, p.Description, p.Enum})
				}
				list = append(list, info)
			}
			if a.output == "table" {
				rows := make([]map[string]any, len(list))
				for i, c := range list {
					rows[i] = map[string]any{"command": c.Command, "risk": string(c.Risk), "allowed": c.Allowed, "summary": c.Summary}
				}
				return a.table(rows, []string{"command", "risk", "allowed", "summary"})
			}
			b, _ := json.Marshal(map[string]any{"maxRisk": limit, "count": len(list), "commands": list})
			return a.print(b)
		},
	}
	cmd.Flags().StringVar(&risk, "risk", "", "only commands of this risk level")
	return cmd
}

func (a *app) configCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Show what this machine is allowed to do", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	cmd.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "[read] Print the active policy; the token is never shown",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			flagRisk, err := a.flagRisk()
			if err != nil {
				return err
			}
			token := "missing"
			if src := cfg.TokenSource(a.env.Getenv); src != "" {
				token = "from " + src
			}
			servers := any("all")
			if len(cfg.Servers) > 0 {
				servers = cfg.Servers
			}
			b, _ := json.Marshal(map[string]any{
				"configFile":        cfg.Path,
				"configFileExists":  cfg.Exists,
				"maxRisk":           policy.Effective(cfg, flagRisk),
				"servers":           servers,
				"allowGlobal":       cfg.AllowGlobal,
				"destructivePrompt": cfg.DestructivePrompt,
				"token":             token,
				"baseUrl":           cfg.BaseURL,
				"note":              "maxRisk is set only in the config file, by a person. No flag or environment variable raises it.",
			})
			return a.print(b)
		},
	})
	return cmd
}

func (a *app) apiCommand() *cobra.Command {
	var (
		bodyArg string
		queries []string
		dry     bool
	)
	cmd := &cobra.Command{
		Use:   "api <METHOD> <path>",
		Short: "[read for GET, destructive otherwise] Send a raw API request",
		Long: `Send a raw request to a path under the API base URL, for endpoints that have
no command yet.

GET is treated as read. Every other method is treated as destructive, because
the CLI cannot know what it does, and always needs a person to approve it at
an interactive terminal.

  runcloud api GET /servers --query page=2`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			method, path := strings.ToUpper(args[0]), args[1]
			switch method {
			case "GET", "POST", "PATCH", "PUT", "DELETE":
			default:
				return usageErr("unsupported method %q", args[0])
			}
			// A raw path is taken literally: plain segments only. No empty
			// segment, no percent-encoding, no dots-only segment. That keeps the
			// path the server routes identical to the path checked here.
			if !strings.HasPrefix(path, "/") || len(path) < 2 {
				return usageErr("path must start with /; use --query k=v for query parameters")
			}
			segments := strings.Split(path, "/")
			for _, seg := range segments[1:] {
				if !validID.MatchString(seg) || strings.Contains(seg, "..") {
					return usageErr("path segment %q is not allowed (letters, digits, - _ . : only; no empty segments)", seg)
				}
			}
			query := url.Values{}
			for _, kv := range queries {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return usageErr("--query wants key=value, got %q", kv)
				}
				if strings.EqualFold(k, "_method") {
					return usageErr("--query must not set %q", k)
				}
				query.Add(k, v)
			}

			cfg, err := a.config()
			if err != nil {
				return err
			}
			flagRisk, err := a.flagRisk()
			if err != nil {
				return err
			}
			op := catalog.Operation{ID: "raw", Command: []string{"api", method, path}, Risk: catalog.Destructive, Method: method, Path: path}
			if method == "GET" {
				op.Risk = catalog.Read
			}
			var body map[string]any
			if bodyArg != "" {
				if method == "GET" {
					return usageErr("--body cannot be used with GET")
				}
				data, err := a.readBodyArg(bodyArg)
				if err != nil {
					return err
				}
				dec := json.NewDecoder(bytes.NewReader(data))
				dec.UseNumber()
				if err := dec.Decode(&body); err != nil || body == nil {
					return usageErr("--body must be a JSON object")
				}
				if err := checkBody(body); err != nil {
					return err
				}
			}
			req := policy.Request{Op: op, Cfg: cfg, FlagMaxRisk: flagRisk, Raw: true, BodyServers: append(bodyServers(body), queryServers(query)...)}
			if strings.EqualFold(segments[1], "servers") && len(segments) > 2 {
				req.Server = segments[2]
			}
			if r := policy.Check(req); r != nil {
				return refused(r)
			}
			var payload any
			if len(body) > 0 {
				payload = body
			}
			if dry {
				return a.dryRun(cfg, op, req, op.Path, query, payload)
			}
			c, err := a.client(cfg)
			if err != nil {
				return err
			}
			if policy.NeedsPrompt(req) {
				if err := a.prompt(op.Name(), method, c.URL(op.Path, query)); err != nil {
					return err
				}
			}
			resp, err := c.Do(cmd.Context(), method, op.Path, query, payload)
			if err != nil {
				return fromAPI(err)
			}
			out := resp.Body
			if len(bytes.TrimSpace(out)) == 0 {
				out, _ = json.Marshal(map[string]any{"ok": true, "status": resp.Status})
			}
			return a.print(out)
		},
	}
	cmd.Flags().StringVar(&bodyArg, "body", "", "request body as JSON: inline, @file, or - for stdin")
	cmd.Flags().StringArrayVar(&queries, "query", nil, "query parameter as key=value (repeatable)")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "show the request that would be sent, and send nothing")
	return cmd
}
