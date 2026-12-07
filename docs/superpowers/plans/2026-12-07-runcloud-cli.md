# runcloud-cli Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Go CLI covering the RunCloud API v3, with a risk level on every command and a policy that agents cannot raise.

**Architecture:** Spec fragments (one OpenAPI YAML per docs page) are joined with a hand-curated catalog by doc id. `go generate` compiles both into one embedded `operations.json`. At startup the binary builds its `cobra` tree from that file. A policy engine sits between every command and the HTTP client.

**Tech Stack:** Go 1.26, `spf13/cobra`, `gopkg.in/yaml.v3`, `BurntSushi/toml`, `golang.org/x/term`.

**Spec:** `docs/superpowers/specs/2026-12-07-runcloud-cli-design.md`

## Global Constraints

- Module path `github.com/fernando-789-mx/runcloud-cli`. Binary `runcloud`.
- Base URL `https://manage.runcloud.io/api/v3`. `perPage` maximum 40.
- Risk levels, in order: `read`, `write`, `destructive`. Default `max_risk` is `read`.
- Config file: `<OS user home>/.config/runcloud/config.toml`. Home comes from `os/user`, never `$HOME` or `XDG_CONFIG_HOME`.
- No flag or environment variable raises `max_risk`. `--max-risk` only lowers it.
- Token comes from `RUNCLOUD_TOKEN` or the config's `token_command`. Never a flag. Never printed.
- No test calls the real API.
- No commits until the owner asks.

## Review Focus

- Path parameter value containing `/` or `..`: must be escaped, never change the request path.
- `--confirm` value differing from the resource name only in case or whitespace: refuse.
- Config file with an unknown `max_risk` value: fail closed at `read` with a clear error.
- API returns a non-JSON body (HTML error page): report as an error with the status, do not crash.
- `--all` on a list whose `meta.pagination` is missing: stop after the first page instead of looping.

## Exit codes

0 ok, 1 internal, 2 usage, 3 refused by policy, 4 auth (401/403), 5 not found, 6 validation (422), 7 rate limited, 8 server error, 9 network.

## Files

| Path | Responsibility |
|---|---|
| `tools/specsync/` | Fetch sidebar and fragments, extract YAML, write `spec/fragments/api-<id>.yaml` and `spec/index.txt` |
| `spec/fragments/` | Extracted fragments, never hand-edited |
| `catalog/operations.yaml` | Hand-curated: id, command, risk, path, confirm, fixed_body, also, skip |
| `tools/gen/` | Join fragments and catalog into `internal/catalog/operations.json` and `docs/risk-table.md` |
| `internal/catalog/` | Operation types, embedded JSON loader, completeness rules |
| `internal/config/` | Load and validate the config file |
| `internal/policy/` | Decide allow or refuse from risk, config, allowlist, confirm, terminal |
| `internal/client/` | HTTP client: bearer auth, 429 retry, error mapping, pagination |
| `internal/cli/` | Cobra tree from the catalog, hand-written commands, output, exit codes |
| `cmd/runcloud/main.go` | Entry point |

## Tasks

### Task 1: Spec sync

- [ ] `specsync.ExtractYAML(markdown []byte) ([]byte, error)` returns the first fenced `yaml` block; error when the input is a Cloudflare challenge page or has no block.
- [ ] `specsync.ParseSidebar(html []byte) []Entry` with `Entry{ID, Title, Group string}`; `Group` is the sidebar folders joined with ` / `.
- [ ] `main`: `-from-dir <dir>` reads local `.md` files; default mode fetches one at a time with a 1.5 s pause and up to 5 retries with growing backoff. Prints new and removed ids against the existing `spec/index.txt`.
- [ ] Tests: extraction from a real fragment fixture, challenge page rejected, sidebar parse returns ids with groups.

### Task 2: Catalog and generator

- [ ] `catalog/operations.yaml`: one entry per doc id. Paths are canonical: every parameter in braces with a short name (`{server}`, `{webapp}`, `{database}`), which is also the flag name.
- [ ] `catalog.Operation` JSON: `id, command []string, risk, method, path, summary, pathParams []string, query []Param, body []Param, bodyRequired bool, fixedBody map, confirm *Confirm, list bool`. `Param{name, flag, type, required, description, enum}`. `Confirm{lookup, field, param string}`: either `lookup` (GET path template) plus `field`, or `param` (repeat that path parameter's value).
- [ ] `tools/gen`: resolves `$ref` inside a fragment, takes method, query parameters and top-level body properties from it. Scalars and arrays of scalars become `Param`; nested objects are left to `--body`.
- [ ] `catalog.Validate(ops, fragmentIDs) []error`: fragment without entry, entry without fragment, duplicate command path, destructive without confirm, unknown risk, path parameter in `confirm.lookup` missing from `path`.
- [ ] `docs/risk-table.md` generated, grouped by risk.
- [ ] Tests: validation rules each with a failing case; the real catalog validates clean.

### Task 3: Config and policy

- [ ] `config.Load(path string) (Config, error)`; `Config{MaxRisk, Servers []string, AllowGlobal bool, DestructivePrompt bool (default true), TokenCommand, BaseURL string}`. Missing file gives defaults at `read`. Unknown `max_risk` is an error.
- [ ] `policy.Check(req Request) *Refusal` where `Request{Op, PathValues, Config, FlagMaxRisk, Raw bool}`. Order: risk against the lower of config and flag, then allowlist.
- [ ] `policy.NeedsConfirm(op) bool`, `policy.NeedsPrompt(op, cfg, raw) bool`.
- [ ] Tests: table over every combination of risk and max_risk; allowlist hit, miss, global at read and at write, `allow_global`; `--max-risk` above config has no effect; raw non-GET always prompts.

### Task 4: HTTP client

- [ ] `client.New(baseURL, token string, hc *http.Client)`; `Do(ctx, method, path string, query url.Values, body any) (*Response, error)`.
- [ ] `*client.APIError{Kind, Status, Message, Details}` mapped from status. Non-JSON bodies are kept as a truncated string in `Details`.
- [ ] 429: up to 3 retries, honoring `Retry-After`, else 1 s, 2 s, 4 s.
- [ ] `ListAll` walks pages using `meta.pagination.total_pages`; stops after one page when the block is absent.
- [ ] Tests with `httptest`: auth header sent, each status maps to its kind, retry then success, retry exhausted, HTML body, pagination merge.

### Task 5: CLI

- [ ] Tree built from the embedded catalog. Path parameters are required flags. Query and body parameters are optional flags; a body flag that collides with another flag is named `--body-<name>`.
- [ ] Global flags: `--output json|table`, `--dry-run`, `--confirm`, `--body`, `--max-risk`. List commands add `--page`, `--per-page`, `--all`.
- [ ] Run order: build request, policy check, dry-run exit, confirm lookup and compare, prompt, send, print.
- [ ] Hand-written: `ping`, `commands`, `config show`, `api`.
- [ ] Errors as JSON on stderr with the exit codes above.
- [ ] Tests against a fake server: a read succeeds with defaults; a write is refused at `read` with exit 3 and sends nothing; dry-run sends nothing and hides the token; destructive without `--confirm` refused; wrong confirm refused after one GET and no DELETE; right confirm with no terminal refused; right confirm with `destructive_prompt=false` sends; allowlist; path value with `/` is escaped; token never in stdout or stderr across all of these.

### Task 6: Release and docs

- [ ] `README.md`, `LICENSE` (MIT), `AGENTS.md`, `skills/runcloud/SKILL.md`, `.goreleaser.yaml`, `.github/workflows/ci.yml`, `Makefile`.
- [ ] `go vet ./...` and `go test ./...` clean.
