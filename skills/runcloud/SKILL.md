---
name: runcloud
description: Use when inspecting or changing RunCloud servers, web applications, Git deployments, databases, SSL certificates, cron jobs, supervisor jobs, firewall rules or backups with the `runcloud` CLI.
---

# RunCloud CLI

`runcloud` wraps the RunCloud API v3. Every command has a risk level and the machine has a ceiling set by a person.

## Before anything else

```sh
runcloud config show          # maxRisk: read | write | destructive
runcloud commands <prefix>    # commands, risk, allowed, flags
```

## Doing work

- Find ids with `list` commands, then act on them.
- Run changes with `--dry-run` first, then for real.
- For nested request bodies use `--body @file.json`. Flags override its fields.
- Lists: `--all` fetches every page.

## When a command is refused (exit code 3)

Stop. Report to the user: the command, what it would have done, and the refusal message. Do not edit `~/.config/runcloud/config.toml`, call the API directly, or search for another route. The limit is deliberate.

## Destructive commands

They need `--confirm <current name of the target>` and, by default, a person typing `yes` at a terminal. If no terminal is attached, hand the user the exact command.

`--confirm` is a check that the ids point at what you think they do. Fetch the resource, read its name, pass it. Never guess it.

## Exit codes

0 ok, 2 usage, 3 refused, 4 auth or forbidden, 5 not found, 6 validation, 7 rate limited, 8 server error, 9 network.
