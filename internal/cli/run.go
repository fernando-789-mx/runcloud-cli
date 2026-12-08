// Package cli is the runcloud command-line interface.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
	"github.com/fernando-789-mx/runcloud-cli/internal/client"
	"github.com/fernando-789-mx/runcloud-cli/internal/config"
	"github.com/fernando-789-mx/runcloud-cli/internal/policy"
)

// Exit codes. They are part of the tool's contract with scripts and agents.
const (
	ExitOK         = 0
	ExitInternal   = 1
	ExitUsage      = 2
	ExitRefused    = 3
	ExitAuth       = 4
	ExitNotFound   = 5
	ExitValidation = 6
	ExitRateLimit  = 7
	ExitServer     = 8
	ExitNetwork    = 9
)

// Env is everything the CLI takes from the outside world, so tests can
// replace each piece.
type Env struct {
	Stdout, Stderr io.Writer
	Stdin          io.Reader
	IsTTY          func() bool         // is a person at the terminal?
	Getenv         func(string) string // environment lookup
	ConfigPath     string              // empty means config.DefaultPath()
	HTTP           *http.Client        // nil means a default client
	Version        string
	// NewClient lets tests adjust the API client (for example to skip waits).
	NewClient func(baseURL, token string, hc *http.Client) *client.Client
}

type cliError struct {
	Kind    string
	Message string
	Exit    int
	Status  int
	Details any
}

func (e *cliError) Error() string { return e.Message }

func usageErr(format string, a ...any) *cliError {
	return &cliError{Kind: "usage", Message: fmt.Sprintf(format, a...), Exit: ExitUsage}
}

func refused(r *policy.Refusal) *cliError {
	return &cliError{Kind: "refused", Message: r.Message, Exit: ExitRefused, Details: map[string]any{"reason": r.Reason}}
}

func fromAPI(err error) error {
	var e *client.APIError
	if !errors.As(err, &e) {
		return err
	}
	exit := map[string]int{
		client.KindAuth: ExitAuth, client.KindForbidden: ExitAuth, client.KindNotFound: ExitNotFound, client.KindValidation: ExitValidation,
		client.KindRateLimit: ExitRateLimit, client.KindServer: ExitServer, client.KindNetwork: ExitNetwork,
	}[e.Kind]
	if exit == 0 {
		exit = ExitInternal
	}
	return &cliError{Kind: e.Kind, Message: e.Message, Exit: exit, Status: e.Status, Details: e.Details}
}

type app struct {
	env     Env
	ops     []catalog.Operation
	output  string
	maxRisk string
}

// Run executes the CLI and returns its exit code.
func Run(args []string, env Env) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	if env.IsTTY == nil {
		env.IsTTY = func() bool { return false }
	}
	if env.NewClient == nil {
		env.NewClient = client.New
	}
	if env.Version == "" {
		env.Version = "dev"
	}
	a := &app{env: env}

	ops, err := catalog.Load()
	if err != nil {
		return a.fail(&cliError{Kind: "internal", Message: err.Error(), Exit: ExitInternal})
	}
	a.ops = ops

	root := &cobra.Command{
		Use:   "runcloud",
		Short: "Unofficial command-line client for the RunCloud API v3",
		Long: `Unofficial command-line client for the RunCloud API v3, built to be safe for
coding agents.

Every command has a risk level: read, write or destructive. This machine's
ceiling is set by a person in the config file (see "runcloud config show").
No flag or environment variable raises it. A refused command exits with code 3.

Start with:
  runcloud commands            every command, its risk and its flags (JSON)
  runcloud config show         what this machine is allowed to do
  runcloud ping                check the API token`,
		Version:       env.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
		// Checked before any command runs, so a bad value can never follow a request.
		PersistentPreRunE: func(*cobra.Command, []string) error {
			if a.output != "json" && a.output != "table" {
				return usageErr("--output must be json or table")
			}
			_, err := a.flagRisk()
			return err
		},
	}
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)
	root.SetIn(env.Stdin)
	root.SetArgs(args)
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&a.output, "output", "json", "output format: json or table")
	root.PersistentFlags().StringVar(&a.maxRisk, "max-risk", "", "lower the allowed risk for this run: read, write or destructive (cannot raise it)")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageErr("%v", err) })

	a.addBuiltins(root)
	a.addOperations(root)

	if err := root.Execute(); err != nil {
		var ce *cliError
		if !errors.As(err, &ce) {
			ce = usageErr("%v", err)
		}
		return a.fail(ce)
	}
	return ExitOK
}

func (a *app) fail(e *cliError) int {
	body := map[string]any{"kind": e.Kind, "message": e.Message}
	if e.Status != 0 {
		body["status"] = e.Status
	}
	if e.Details != nil {
		body["details"] = e.Details
	}
	enc := json.NewEncoder(a.env.Stderr)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"error": body})
	return e.Exit
}

func (a *app) config() (config.Config, error) {
	path := a.env.ConfigPath
	if path == "" {
		p, err := config.DefaultPath()
		if err != nil {
			// No trustworthy place to read a policy from: stay read-only.
			return config.Defaults("(no config file: " + err.Error() + ")"), nil
		}
		path = p
	}
	cfg, err := config.Load(path)
	if err != nil {
		return cfg, &cliError{Kind: "config", Message: err.Error() + ". Nothing was run.", Exit: ExitUsage}
	}
	return cfg, nil
}

func (a *app) flagRisk() (catalog.Risk, error) {
	if a.maxRisk == "" {
		return "", nil
	}
	r, err := catalog.ParseRisk(a.maxRisk)
	if err != nil {
		return "", usageErr("--max-risk: %v", err)
	}
	return r, nil
}

func (a *app) client(cfg config.Config) (*client.Client, error) {
	token, err := cfg.Token(a.env.Getenv)
	if err != nil {
		return nil, &cliError{Kind: client.KindAuth, Message: err.Error(), Exit: ExitAuth}
	}
	c := a.env.NewClient(cfg.BaseURL, token, a.env.HTTP)
	c.UserAgent = "runcloud-cli/" + a.env.Version
	return c, nil
}

// group returns the command for a path of group names, creating it as needed.
func group(root *cobra.Command, cache map[string]*cobra.Command, path []string) *cobra.Command {
	if len(path) == 0 {
		return root
	}
	key := strings.Join(path, " ")
	if c, ok := cache[key]; ok {
		return c
	}
	parent := group(root, cache, path[:len(path)-1])
	c := &cobra.Command{
		Use:   path[len(path)-1],
		Short: "Commands for " + key,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageErr("unknown command %q for %q; run %q", args[0], cmd.CommandPath(), cmd.CommandPath()+" --help")
			}
			return cmd.Help()
		},
	}
	parent.AddCommand(c)
	cache[key] = c
	return c
}
