# runcloud-cli

An unofficial command-line client for the [RunCloud API v3](https://runcloud.io/docs/api/v3/doc-625011), built so that coding agents can operate RunCloud servers without being able to break things by accident.

Not affiliated with or endorsed by RunCloud.

> **Status: pre-release.** All 238 commands are tested against a mock API. They have not yet been verified against the live RunCloud API, and the public spec they are generated from has known errors. Expect corrections.

## What it does

- Covers every documented v3 endpoint: 238 commands for servers, web apps, Git deployment, databases, SSL, cron, supervisor, firewall, backups, atomic deployment, WordPress tools and integrations.
- Gives every command a risk level, **read**, **write** or **destructive**, assigned by a person and listed in [docs/risk-table.md](docs/risk-table.md).
- Refuses anything above the level set in a config file. No flag or environment variable raises that level.
- Prints JSON by default, with stable error objects and exit codes.

## Install

Download a binary for macOS or Linux (amd64, arm64) from the
[releases page](https://github.com/fernando-789-mx/runcloud-cli/releases), unpack it and put `runcloud` on your `PATH`:

```sh
tar -xzf runcloud_*_darwin_arm64.tar.gz
sudo mv runcloud /usr/local/bin/
runcloud --version
```

Or with Go:

```sh
go install github.com/fernando-789-mx/runcloud-cli/cmd/runcloud@latest
```

Or build from a checkout:

```sh
make build        # writes ./bin/runcloud
```

## Quick start

```sh
export RUNCLOUD_TOKEN=...       # Workspace > Settings > API Management

runcloud ping
runcloud server list
runcloud webapp list --server 12 --output table
runcloud commands webapp git    # what exists, its risk, its flags
```

With no config file the tool is read-only. That is the intended default for an agent.

## Risk levels

| Level | Meaning | Count |
|---|---|---|
| `read` | Changes nothing. | 77 |
| `write` | Creates or changes something that can be put back through the API. | 90 |
| `destructive` | Deletes, overwrites data, can take a site or server offline, can lock you out, or cannot be undone. | 71 |

Many destructive commands are not `DELETE` calls. The level also covers anything that:

- runs a command or script on the server: cron jobs, supervisor jobs, deployment scripts, forced deployments;
- grants access: SSH keys, system users, WordPress magic login links;
- overwrites a secret or password, or data: integration credentials, backup restores, staging pushes;
- can cut you off: SSH config, firewall deploys, IP changes, `systemctl` actions.

So at `write` an agent can create databases, domains, web apps and SSL certificates, and change settings, but cannot run code on the server or deploy.

## Configuration

One file, `~/.config/runcloud/config.toml`:

```toml
max_risk = "write"            # read (default), write or destructive
servers = [12, 34]            # optional: the only servers that may be touched
allow_global = false          # under `servers`, allow changes to account-wide resources
destructive_prompt = true     # ask a person at a terminal before destructive commands
token_command = "security find-generic-password -s runcloud -w"   # optional
```

Design choices that matter for safety:

- The file's location comes from the operating system's user database, not from `$HOME` or `XDG_CONFIG_HOME`. There is no flag to point at another file. If the user is not in that database (some containers), the tool stays read-only.
- `--max-risk` exists and can only **lower** the level for one run.
- There are no named profiles. A profile switch would let an agent pick the most permissive one.
- A config file with an error stops everything. The tool does not guess at a policy.
- The token comes from `RUNCLOUD_TOKEN` or `token_command`. It is never a flag and never printed.
- Proxy environment variables (`HTTPS_PROXY` and similar) are ignored and redirects are not followed, so the token only goes to the configured API host.
- Ids accept letters, digits and `- _ . :` only, and a request body may not contain `_method`. Both could otherwise make the server run a different endpoint than the command names.

Check the active policy with `runcloud config show`.

## Destructive commands

A destructive command needs three things:

1. `max_risk = "destructive"` in the config file.
2. `--confirm <name>`, the current name of the target, or of its nearest named parent. The tool fetches the resource and compares before changing anything, so a mistyped id cannot hit the wrong resource.

   ```sh
   runcloud webapp delete --server 12 --webapp 34 --confirm shop-production
   ```
3. A person typing `yes` at an interactive terminal. Agents normally have no terminal, so by default they cannot complete a destructive command at all. Set `destructive_prompt = false` to allow unattended destructive runs.

Every non-read command accepts `--dry-run`, which prints the request and sends nothing.

## The limits of this protection

Be clear about what the tool can and cannot guarantee.

- An agent with unrestricted shell access can edit the config file. The file is a real boundary only if the agent's harness denies writes to it, or the agent runs as a different OS user.
- An agent that holds the token can call the API directly with `curl`. To prevent that, supply the token through `token_command` from a store the agent cannot read on its own.
- The terminal check stops ordinary unattended runs. A process that deliberately fakes a terminal (`script`, a pty library) gets past it. Keep `max_risk` below `destructive` on machines where that matters.
- The risk levels are human judgment over a spec with errors. Review [docs/risk-table.md](docs/risk-table.md) for your own tolerance.

The tool makes accidents hard. It is not a sandbox.

## Command reference

```sh
runcloud commands                         # everything, as JSON
runcloud commands --risk destructive --output table
runcloud <command> --help
```

Shape: `runcloud <resource> [<sub-resource>] <verb> [flags]`.

- Ids in the path are required flags: `--server`, `--webapp`, `--database`, and so on.
- Body fields are flags in kebab case (`domainName` becomes `--domain-name`). For nested or large bodies use `--body '{...}'`, `--body @file.json` or `--body -`. Flags override fields from `--body`.
- List commands accept `--page`, `--per-page` (maximum 40) and `--all`.
- `runcloud api <METHOD> <path>` sends a raw request. `GET` is read. Anything else is destructive and always needs a person at a terminal.

## Output and exit codes

Results go to stdout as JSON (`--output table` for people). Errors go to stderr:

```json
{"error": {"kind": "refused", "message": "...", "details": {"reason": "risk"}}}
```

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | internal error or unexpected HTTP status |
| 2 | usage or config error |
| 3 | refused by policy |
| 4 | authentication (401 or no token, kind `auth`) or the API said the action is not allowed in the current state (403, kind `forbidden`) |
| 5 | not found (404) |
| 6 | validation (422) |
| 7 | rate limited (429, after 3 retries) |
| 8 | server error (5xx) |
| 9 | network error |

## For agents

See [AGENTS.md](AGENTS.md) and [skills/runcloud/SKILL.md](skills/runcloud/SKILL.md).

## How it is built

RunCloud publishes no single OpenAPI file. Each docs page has a markdown twin with a one-operation OpenAPI document.

- `tools/specsync` downloads those into `spec/fragments/`, slowly and politely.
- `catalog/operations.yaml` is written by hand: a command name, a risk level and a corrected path for each docs page.
- `go generate ./...` joins the two into `internal/catalog/operations.json`, which is compiled into the binary, and into `docs/risk-table.md`.

The build fails if any documented endpoint has no catalog entry, so nothing ships unclassified.

To pick up API changes:

```sh
make sync        # refresh spec/fragments; prints new and removed pages
# add catalog entries for new pages, then:
make generate test
```

## License

MIT. See [LICENSE](LICENSE).
