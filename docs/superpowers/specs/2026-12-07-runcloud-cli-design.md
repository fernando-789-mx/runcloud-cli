# runcloud-cli — design

Date: 2026-12-07. Status: approved by the owner on 2026-12-07 ("build everything, with mocked tests"); live verification done on 2026-12-07 (see the last section).

Items marked **(call)** were decided by the author of this document, not by the project owner. The owner can overrule any of them.

## Intent

A command-line tool that covers nearly all of the RunCloud API v3, built so that coding agents (Claude Code, Codex and similar) can operate RunCloud servers usefully without being able to break things by accident.

It is used first by the owner and their company (789.mx). It is also meant to be published as an open source package, one of the owner's first, so it must be installable and understandable by strangers.

## Goals

1. Every documented v3 endpoint is reachable as a command.
2. Every command has a risk level, and the tool refuses anything above the level the human has allowed.
3. An agent can discover what exists, what each command needs, and how risky it is, without reading external docs.
4. Output is machine-readable by default and stable enough to script against.
5. One static binary, installable with one command on macOS and Linux.
6. When RunCloud adds or changes endpoints, updating the tool is a re-sync plus a few lines of curation, not a rewrite.

## Non-goals (v1)

- An MCP server. The command catalog is designed so one can be added later.
- A TUI or interactive wizard.
- SSH access to servers, log tailing, or anything the API does not offer.
- Windows packaging. The binary should compile for Windows, but it is not tested or released.
- API v2.

## Anti-goals

The project has failed, even if it works, when any of these is true:

- An agent can raise its own permission level by adding a flag or an environment variable to a command.
- An endpoint ships without a human-assigned risk level.
- The API token appears in output, logs, error messages or `--dry-run` output.
- A destructive command runs against the wrong resource because an ID was mistyped.

## Constraints and facts found

- Base URL `https://manage.runcloud.io/api/v3`. Bearer token from Workspace > Settings > API Management. `GET /ping` returns `{"message":"pong"}`.
- List endpoints paginate with `page` and `perPage` (maximum 40).
- Rate limits are per endpoint and not published. Responses carry `X-RateLimit-Limit` and `X-RateLimit-Remaining`. Over the limit returns 429.
- Documented status codes: 200, 401, 403, 404, 422, 429, 50x. No error body schema is documented.
- There is no single OpenAPI file. Each endpoint page has a markdown twin at `https://runcloud.io/docs/api/v3/api-<id>.md` that contains a one-operation OpenAPI 3.0.1 YAML document. The sidebar of `https://runcloud.io/docs/api/v3/doc-625011` lists every id in plain HTML.
- On 2026-12-07 the sidebar listed 239 endpoint ids. 228 were fetched and parsed: 76 GET, 72 POST, 47 PATCH, 27 DELETE, 6 PUT. The other 11 returned a Cloudflare challenge page when fetched four at a time, so the sync tool must fetch slowly and retry.
- Whether RunCloud API tokens can be scoped (read-only, per server) was not checked.
- Go is installed on the owner's machine. The directory is empty and is not yet a git repository.

### The spec is unreliable in specific ways

The builder must expect these, because they rule out a plain "merge and generate" approach:

- Path parameters are mostly written without braces (`/servers/serverId/webapps/webappId`), sometimes with (`/servers/{serverId}/...`), and the same parameter has several spellings (`webAppId`, `webappId`, `databaseUserId`, `dbUserId`).
- Some paths contain example values instead of parameters (`/backups/113/snapshots/6/restore`, `/settings/externalapi/318`).
- At least one path has a typo (`/servers/{serverId/settings/scheduled-maintenance`) and one carries a stray `/api/v3` prefix.
- Many documented operations share a method and path and differ only in the request body: 15 creates and 15 updates on `/settings/externalapi`, four creates on `/backups`, three restores, two SSL object reads. A merged OpenAPI document cannot hold them as separate operations.
- The method does not indicate risk. Dangerous non-DELETE operations include restoring a backup over a live web app, syncing WordPress staging to production, changing the server IP, stopping a service with `systemctl`, deploying firewall rules, running the disk cleaner, applying patches, and force deploys.

## Approaches considered

**A. Generate everything from the spec.** A script downloads the fragments and the commands are derived from them. Full coverage at once and cheap to update. Command names and help would be only as good as the spec, and risk could only be guessed from the HTTP method, which is wrong for the cases above.

**B. Hand-write a curated subset.** About 60 endpoints, each written by hand. Best experience for common tasks, but partial coverage, and every new endpoint is manual work.

**C. Hybrid: generated base plus a hand-curated catalog.** The spec supplies parameters and body schemas. A hand-maintained file supplies the command name, risk level and fixes for each operation.

The owner chose **C**. It gives full coverage, and the risk table has to be written by hand under any approach.

Language: the owner first considered Rust and Laravel Rust, then chose **Go**. Laravel Rust is a web framework at version 0.2 whose console commands are an accessory to a web app.

## Design

### Two sources, joined by doc id

1. **Spec fragments**: `spec/fragments/api-<id>.yaml`, one per endpoint, extracted from the docs. Committed to the repo, never edited by hand.
2. **Catalog**: `catalog/operations.yaml`, written by hand. One entry per doc id.

The key is the doc id, not method plus path, because method plus path is not unique.

A catalog entry holds:

- `id`: the doc id.
- `command`: the command path, for example `[webapp, git, deploy]`.
- `risk`: `read`, `write` or `destructive`.
- `path`: the corrected path template with normalized parameter names, when the fragment's path is wrong or inconsistent.
- `confirm`: for destructive operations, which resource's name the caller must repeat (see Safety).
- `fixed_body`: body fields that select a variant, for example `{type: cloudflare}` for integration creates, when the spec shows such a discriminator.
- `summary`: optional replacement help text.
- `also`: other doc ids that describe the same request. Used when two pages document one identical call, such as the two SSL object reads. They become one command.

Operations that share a method and path but take different bodies each get their own command (`backup create local`, `backup create external`), with flags from their own body schema. If the spec shows a discriminator field it goes in `fixed_body`. If it shows none, the commands differ only in help and flags.
- `skip`: optional, with a reason, for an endpoint deliberately left out.

### Build pipeline

- `tools/specsync`: fetches the sidebar and the fragments, sequentially with retry and backoff, and rewrites `spec/fragments/`. Run by a maintainer, not in CI. Its diff shows what RunCloud changed. It prints ids that are new and ids that disappeared.
- `go generate`: joins fragments and catalog into one compact `operations.json`, embedded in the binary with `go:embed`. **(call)**
- At startup the binary builds its `cobra` command tree from that embedded file. No Go code is generated per endpoint. **(call)**
- A test fails the build when a fragment has no catalog entry, a catalog entry has no fragment, two entries share a command path, or a destructive entry has no `confirm`. This test is what enforces "no endpoint ships unclassified".
- `go generate` also writes `docs/risk-table.md`: every command with its method, path, risk and confirm target, grouped by risk. The owner reviews the **whole** table at the end of each delivery stage, not only the destructive rows, because an operation wrongly marked `write` would skip the destructive gates. **(call)**

### Command shape

`runcloud <resource> [<sub-resource>] <verb> [flags]`

```
runcloud server list
runcloud server get --server 12
runcloud webapp list --server 12
runcloud webapp git deploy --server 12 --webapp 34
runcloud database create --server 12 --name shop --collation utf8mb4_unicode_ci
runcloud integration create cloudflare --body @cf.json
runcloud backup snapshot restore --backup 113 --snapshot 6 --confirm shop-production
```

- Path parameters become required flags with one spelling each (`--server`, `--webapp`, `--database`).
- Top-level scalar body fields become flags. Nested or large bodies use `--body @file.json` or `--body -` for stdin. Flags override fields from `--body`.
- Lists accept `--page`, `--per-page` (capped at 40) and `--all`, which walks every page.
- Verbs are standardized: `list`, `get`, `create`, `update`, `delete`, plus named actions (`deploy`, `restore`, `rebuild`).
- Naming every one of the 239 operations is the builder's job, following these patterns.

Hand-written commands, not from the catalog:

- `runcloud ping`: checks the token.
- `runcloud commands [--json] [--risk <level>]`: lists every command with risk, required flags and summary. This is how agents discover the tool.
- `runcloud config show`: prints the active profile and effective permission level, with the token redacted.
- `runcloud api <METHOD> <path>`: raw escape hatch. Classified by method: GET is `read`, everything else is `destructive`, since the tool cannot know better. **(call)**

### Safety model **(call, proposed to the owner and not yet explicitly confirmed)**

Three levels: `read`, `write`, `destructive`. Rough guide for classification:

- `read`: no change on RunCloud or the server.
- `write`: creates or changes something, and the change can be undone through the API without data loss.
- `destructive`: deletes something, overwrites data, can take a site or server offline, can lock the owner out, or cannot be undone. When unsure, classify higher.

Where the permission level comes from:

- One config file, `.config/runcloud/config.toml` under the user's home directory. It holds a token source, a `max_risk` (default `read`) and an optional `servers` allowlist of server ids.
- The home directory is taken from the operating system's user database, not from `$HOME` or `XDG_CONFIG_HOME`, and there is no flag or variable that points the tool at another config file. Otherwise an agent could supply its own.
- v1 has **no named profiles**. A `--profile` flag would let an agent pick a more permissive profile, which is the first anti-goal. Several accounts or per-project limits are a later feature and need their own design.
- There is **no** flag and **no** environment variable that raises `max_risk`. This corrects an earlier suggestion in the conversation that an environment variable could do it: an agent can set an environment variable on its own command line as easily as a flag.
- `--max-risk <level>` exists and can only lower the level for one invocation.
- With no config file, the tool works at `read` using `RUNCLOUD_TOKEN`.

Extra gates for `destructive`, on top of `max_risk = "destructive"`:

- The caller must pass `--confirm <name>`. The tool fetches a resource first, compares its name, and aborts on a mismatch before any change. The catalog entry's `confirm` field says which operation to fetch with and which response field is the name.
- Which resource is confirmed: the target itself when it has a name (server, web app, database, system user). Otherwise the nearest named resource above it in the path, so deleting a domain or restoring into a web app confirms the web app's name, and a firewall deploy or disk clean confirms the server's name. When nothing in the path has a name (an integration, a patch, a backup instance without a label), the value to repeat is the target's id.
- `runcloud api` with a non-GET method cannot look anything up. It always requires the interactive prompt, even when `destructive_prompt = false`. For the allowlist, a raw path starting with `/servers/<id>` counts as that server and any other path counts as global.
- By default the tool also asks for interactive confirmation on a terminal, and refuses when there is no terminal. Agents normally run without one, so by default an agent cannot complete a destructive command at all. A profile can set `destructive_prompt = false` to allow unattended destructive runs. That is a deliberate, human-made choice recorded in a file.

Other safeguards:

- `--dry-run` on every non-read command prints the method, URL and body that would be sent, and sends nothing.
- When a profile has a `servers` allowlist, any command whose path names another server is refused. Commands with no server in the path (integrations, backups, atomic projects, patches) are refused at `write` and above under an allowlist, unless the profile sets `allow_global = true`.
- The token is read from the environment or from a command named in the config (for example a keychain lookup). It is never accepted as a flag and never printed.

Honest limit, to state in the README: an agent with unrestricted shell access can edit the config file. The config file is a boundary only when the agent's harness denies writes to it, or the agent runs as a different user. The strongest boundary is the token itself. If RunCloud offers scoped tokens, the README should recommend a read-only token for agents. The builder should check this.

### Output and errors

- JSON on stdout by default, passed through from the API. `--output table` for people. **(call)**
- Errors are JSON on stderr: `{"error": {"kind", "message", "status", "details"}}`.
- Distinct exit codes: usage error, refused by policy, authentication (401/403), not found, validation (422), rate limited, server error, network. The builder picks the numbers and documents them.
- A policy refusal names the command's risk, the profile's `max_risk`, and where a human changes it, so an agent can report the problem instead of looking for a way around.
- On 429 the tool waits and retries a small bounded number of times, then exits with the rate-limit code.

### For agents

- `runcloud commands --json` is the discovery interface.
- The repo ships a short agent guide (`AGENTS.md` snippet and a `SKILL.md`) explaining the risk levels, `--dry-run`, and that refusals should be reported to the human.

### Testing

- Unit tests for the policy engine, covering every combination of risk, `max_risk`, allowlist, confirm and terminal presence.
- Catalog completeness test (above).
- Command tests against a local fake HTTP server. No test calls the real API.
- A test that searches all output paths for the token string.
- A manual read-only smoke test against the owner's real account before each release.

### Distribution

- MIT license. **(call)**
- Binary named `runcloud`, repo named `runcloud-cli`, README states it is unofficial and not affiliated with RunCloud. **(call)**
- GitHub Releases through `goreleaser` for macOS and Linux (amd64, arm64), a Homebrew tap, and `go install`.
- Go module path: `github.com/fernando-789-mx/runcloud-cli` (owner's decision).

### Delivery order **(call)**

1. Foundation: spec sync, catalog format, generator, policy engine, config, output, `ping`, `commands`, and all `read` operations.
2. All `write` operations, `--dry-run`, body handling.
3. All `destructive` operations with confirm and prompt, the allowlist, release tooling, README and agent guide.

Each stage is usable on its own. Stage 1 alone is already a safe read-only tool for agents.

## Left to the builder

- Go package layout and internal interfaces.
- The command name and risk level of each of the 239 operations, following the patterns and guide above. The owner reviews the generated risk table at the end of each stage.
- Table formatting, exit code numbers, retry counts and backoff timing.
- How `specsync` extracts YAML from the markdown and handles the Cloudflare challenge (slow down and retry; do not try to defeat it).
- Whether body flags are derived for nested objects or left to `--body`.

## Changes after independent review (2026-12-07)

A review of the finished code found gaps in the model above. These were added:

- **Risk guide widened.** Destructive now also covers anything that runs a command or script on the server (cron and supervisor create or update, deployment scripts), grants access (SSH key add, system user create or update, magic login links), or overwrites a stored secret (integration updates). 27 operations moved from write to destructive. **(call)**
- **Config location.** The standard library falls back to `$HOME` in builds without cgo when the user is missing from `/etc/passwd`. The tool now reads `/etc/passwd` itself and consults the library only with `HOME`, `USER` and `LOGNAME` removed. If no home is found the tool runs read-only with no config.
- **Ids** are limited to letters, digits and `- _ . :`. An encoded slash could otherwise reach a different route on the server.
- **`_method`** is rejected in any request body and in `api --query`.
- **Raw `api` paths** must be plain segments: no empty segment, no percent-encoding. The `servers` match for the allowlist ignores case.
- **Allowlist** also checks server ids in query parameters.
- **HTTP client** ignores proxy environment variables and does not follow redirects.
- **`--all`** fails instead of returning a partial list.

Known and accepted: a process that fakes a terminal passes the prompt gate. The README says so.

## Live verification (2026-12-07)

Run against a new RunCloud account with one disposable Hetzner server (nginx, MariaDB).

Passed against the real API: every server, system user, database, database user, cron, supervisor, SSH key, firewall, fail2ban, service, web app, domain, SSL (custom certificate), per-domain SSL, WAF, git (custom provider), installer, WordPress (config, settings, staging, RunCache install/purge/rollback/uninstall), canvas, backup, snapshot, SFTP integration, static and maintenance command that could be reached, including every delete command except `server delete`. The gates were checked live too: a wrong `--confirm` is refused, raw `api` writes are refused without a terminal, a bad token exits 4.

Changes that came out of it:

- `backup` confirm field is `label`, not `name`; every backup delete and snapshot command was refused before this fix.
- Retired, with a new `retired:` list in the catalog: `server ssh-config update-alt` (405) and the six `wordpress hub` commands (410 Gone).
- `server maintenance update` body is documented as a form, so it had no flags; form bodies are now read. New flag `--cron-expression`.
- `webapp git clone` needs `gitHost` and `gitUser` for the custom provider, which the spec omits; added through a new `extra_body` catalog key.
- HTTP 403 is now kind `forbidden` (exit code still 4). RunCloud uses 403 for "not possible in the current state", so reporting a bad token was misleading.

Not verified:

- `server update` (PATCH /settings/meta): the API answered 500 "Server is not responding" on every try while all other calls worked.
- Atomic write commands: `atomic create` answered "The selected web application is invalid" for every app tried, so no project existed to test the rest.
- `server create`, `server delete`, `server change-ip start`: dry-run only, on purpose.
- `patch apply`/`get`/`status`: the account has no patches.
- Integrations other than SFTP, Let's Encrypt SSL and `ssl redeploy`, RunCache `preload`/`upgrade`/magic links: they need real provider credentials, real DNS or a RunCache variant this server does not have.
