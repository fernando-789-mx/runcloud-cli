# Using `runcloud` as an agent

`runcloud` is a CLI for the RunCloud API. It limits what you can do on purpose.

## Rules

1. **Start by looking.** `runcloud config show` tells you the risk level you are allowed. `runcloud commands` lists every command, its risk, whether you may run it (`allowed`), and its flags.
2. **A refusal is final.** Exit code 3 means the policy said no. Tell the user what you wanted to do and why. Do not edit the config file, do not call the API another way, and do not try other flags. No flag or environment variable raises the limit.
3. **Use `--dry-run` first** on any command that changes something. It shows the exact request and sends nothing.
4. **Destructive commands need `--confirm`** with the current name of the target. Look the resource up, read its name, and pass that. If the names do not match, you have the wrong id: stop and check.
5. **Destructive commands usually need a person.** Without an interactive terminal they are refused. Give the user the exact command to run.

## Reading results

- stdout is JSON. Lists are `{"data": [...], "meta": {...}}`. Use `--all` to get every page.
- stderr is `{"error": {"kind", "message", "status", "details"}}`.
- Exit codes: 0 ok, 2 usage, 3 refused, 4 auth or forbidden, 5 not found, 6 validation, 7 rate limited, 8 server error, 9 network.

## Finding ids

```sh
runcloud server list
runcloud webapp list --server <id>
runcloud database list --server <id>
runcloud webapp git get --server <id> --webapp <id>
```

## Working on this repository

- `go generate ./...` after changing `catalog/operations.yaml` or `spec/fragments/`.
- `go test ./...` must pass. No test may call the real API.
- Every new endpoint needs a catalog entry with a risk level. When unsure, classify higher.
- Do not add a flag, environment variable or profile mechanism that raises the allowed risk.
