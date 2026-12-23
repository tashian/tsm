---
name: credential-usage
description: Use whenever a task needs an API key, token, password, database URL, certificate, or other credential. That includes configuring an MCP server, calling an authenticated API with curl, running gh/aws/psql/docker compose against a real service, filling in a .env, or when the user pastes a secret or asks where to keep one. Consult it even when the user never says "secret" or "tsm".
---

# Using credentials from the tsm vault

`tsm` is a Touch ID-gated secrets vault on this Mac. Pull credentials from it instead of asking for them.

- **Allowlisted for you:** `tsm list`, `tsm get`, `tsm status`, `tsm config get ttl`, and `tsm edit <name> --from-file <path>` (only when the user asks you to update or rotate a value).
- **`tsm run`** is yours to use, but the user approves each one.
- **The user's to run:** every other vault change (`add`, other `edit` flags, `remove`, `reset`, `init`, `config set`).
- The first vault access in a session blocks on a Touch ID dialog. Do not kill or retry it. The dialog shows the command that receives the secret, so keep that command short and readable.

## Workflow

1. **Look before asking.** `tsm list <term>... --json` returns the entries where any term appears in the name, display name, description, or a tag, ignoring case. Pass the service and its synonyms (`tsm list aws amazon --json`). Output is a JSON array of `{"name", "display_name", "description", "confirm", "tags", "created", "updated"}`, never values; `updated` is absent until an entry is edited.
   - `--tag project:<repo>` keeps only entries with that whole tag (repeat to require several). Try it first when you work in a repo; it can be combined with terms.
   - `--since 15m` keeps entries created or changed in that window. When the user says they added or fixed an entry, run this instead of listing everything again.
   - One match: use it. Several plausible: ask which. Do not ask for a value while a match exists.
   - None (`[]`): say so, give the user the command below, and stop. It prompts for the value, so the user must run it in their own terminal: it does not work through Claude Code's `!` prefix. Fill in a description that says what the credential is and its account or scope, and tag it with the project:
     ```bash
     tsm add --name <kebab-id> --display-name "…" --description "<what, which account, which scope>" --tags project:<repo>
     ```
   - Only secrets belong in tsm: tokens, keys, passwords, connection strings with a password. Hostnames, API URLs, project ids, ports, and publishable keys are configuration. Never propose storing them in tsm; put them in the project's config or ask the user for them. An entry that is already in tsm is still treated as secret.
   - Failure: exit code 1, empty stdout, and with `--json` stderr holds `{"error": {"code", "name", "message"}}`; `name` is `auth_required`, `auth_unavailable`, `vault_locked`, or `secret_not_found`.
2. **Pick the carrier** (below). Prefer `tsm run` whenever the tool reads an environment variable.
3. **Report the task**, not the credential handling (see "What to tell the user").

## The one rule: the value never lands in an argument list

argv is visible in `ps` and lands in shell history. `$(tsm get x)` inside a flag value breaks the rule, and `eval "$(tsm get x --format 'env X')"` leaves the value in the parent shell. Three carriers respect it:

- **`tsm run --env VAR=name -- cmd`** (`--env` repeats) sets VAR in the child only.
- **`<(tsm get name)`** hands the tool a `/dev/fd/N` path; nothing touches disk. Works when the tool reads the path once.
- **`mktemp`** gives a 0600 file (macOS has no `/dev/shm`). Redirect into it and `rm` it when done.

## Patterns by tool type

**Reads an env var** (gh, aws, openai, PGPASSWORD, most SDKs):

```bash
tsm run --env GITHUB_TOKEN=gh-pat -- gh pr list
tsm run --env PGPASSWORD=pg-prod-password -- psql -h db.example.com -U app mydb -f migrate.sql
```

**MCP servers in `.mcp.json`**: wrap the server command.

```json
{ "mcpServers": { "github": {
    "command": "tsm",
    "args": ["run", "--env", "GITHUB_PERSONAL_ACCESS_TOKEN=gh-pat", "--", "github-mcp-server"] } } }
```

**docker compose**: a bare key under `environment:` (`environment: [SENTRY_DSN]`) passes the variable through, so `tsm run --env SENTRY_DSN=sentry-dsn -- docker compose up worker` needs no `env_file:`. Plain `docker run` has no pass-through: `F=$(mktemp) && tsm get gh-pat --format "env GITHUB_TOKEN" > "$F" && docker run --env-file "$F" img; rm -f "$F"`.

**curl**: `-H @file` reads headers from a file, and `printf` is a shell builtin, so the token reaches curl only through a file descriptor. `-H "Authorization: Bearer $(tsm get gh-pat)"` puts it in argv.

```bash
curl -H @<(printf 'Authorization: Bearer %s\n' "$(tsm get gh-pat)") https://api.github.com/user
```

**Takes a file path** (`--cacert`, `--key-file`): `<(tsm get ca-cert)` when the path is read once; `mktemp` when the tool re-reads it or needs a regular file. libpq needs a plain 0600 `PGPASSFILE`: `tsm get pg-prod --format pgpass > "$F"`, then `PGPASSFILE="$F" psql --no-password …`. `pgpass` expects the stored value to be a full `host:port:db:user:password` row; if the vault holds only the password, use `PGPASSWORD` with `tsm run`.

**`tsm get --format`** offers `env VAR`, `pgpass`, and `aws-credential-process`. It refuses a TTY and cannot be combined with `--to-file`, so redirect into a `mktemp` file. For AWS, put `credential_process = tsm get aws-prod --format aws-credential-process` under a profile in `~/.aws/config`.

**AWS through `tsm aws`**: if `tsm status` shows an `AWS '<name>'` line, the user has AWS access with no stored key. Use the profile (`aws s3 ls --profile tsm`; `tsm-<name>` for other names; check `~/.aws/config`). Never run `tsm aws credentials` yourself; it prints credentials. The first `aws` command in a session prompts Touch ID once, so give one line of warning. That session has the enrolled length (12 hours by default). `tsm aws unlock --duration 1h` starts a shorter one (add `--name <name>` for other names); it prompts Touch ID itself. If it fails because the certificate expired or the key is unusable, offer to renew it with the steps below, or the user can run `tsm aws enroll` in their own terminal.

When `tsm aws` is set up:

- **Just run the `aws` command.** Do not run `aws login` or `aws configure`, and do not edit `~/.aws/config`, to get access. `aws login` refuses a profile that uses tsm and suggests a new profile name; do not do that. It opens the user's browser and keeps a session in a plaintext file that needs no Touch ID.
- **One approval covers the whole session.** Each later `aws` command runs with no prompt. Before a command that deletes or changes something the user did not ask for, stop and ask.
- **Prefer a short session.** If the task needs less than the enrolled length, run `tsm aws unlock --duration 1h` first.
- **On `AccessDenied`, stop.** Tell the user which action was denied. Do not switch to a different profile, such as `admin`, or sign in another way, unless the user tells you to.
- **If the user cancels the Touch ID prompt, or it times out, do not try again.** Ask first.

Use `aws login` only to set up or renew, as below, and only after the user agrees.

To set up or renew `tsm aws` when the user asks:

1. Ask which AWS profile can manage IAM and CloudFormation (not `tsm`; `aws configure list-profiles` shows them). For a new setup, also ask for the region. The policy is `PowerUserAccess` unless you give `--policy`; tell the user that, and offer a narrower one such as `ReadOnlyAccess`.
2. `tsm aws enroll --region <region> [--policy <policy>] --admin-profile <profile> --json`. To renew, leave out `--region` and `--policy`; the policy stays the same. This changes nothing in AWS.
3. Show the user `account`, `acting_as`, `policy_arn`, and `region`, and offer to show the template (`tsm aws template`, no secrets). Wait for a clear yes. A request to set it up is not approval of the account and policy.
4. Run the `deploy_command` from the output unchanged, with `--json`. If it fails, fix the cause and run it again; do not enroll again. It tests the new profile at the end, so warn the user about one Touch ID prompt.
5. If `default_uses_tsm` is false, `aws` commands still need `--profile`. Offer `tsm aws default`, which makes tsm the default AWS profile and renames the current one to `admin`. Wait for a yes.
6. If the output has `"aws_login_files_remain": true`, tell the user that `aws login` keeps sessions in plaintext files, and offer to run `aws logout --all`. Wait for a yes: it signs out every profile that uses `aws login`.

**Writes its own env file** on startup (a test harness dumping `.env.test`): say so before launching, and delete that file when the process exits.

**Owns its own OAuth flow** (`gcloud auth login`, `gh auth login`): use that, not the vault.

## Confirm-gated secrets

Entries with `"confirm": true` prompt Touch ID on every access. The dialog appears in the user's GUI session, so it works from your non-TTY shell. Give one line of warning right before the command: "Running the migration now; you'll get a Touch ID prompt for `pg-prod`." That is the only time Touch ID belongs in your output.

- **No GUI login session** (ssh, cron, CI): `tsm run` refuses and names the secret. Hand the user a command to run where Touch ID is available. Dropping the gate with `tsm edit` is their call.
- **"No Touch ID prompt was shown"** (`auth_unavailable`): macOS refused to show one. Causes: a Magic Keyboard with Touch ID lost its pairing while the lid is closed (macOS blames the lid; a USB cable pairs it again), Touch ID is locked out, or no finger is enrolled. Do not retry. Tell the user the reason in one line and wait.

## A credential the user pastes into chat

1. `mktemp` a path and write the raw value there with your file-editing tool. Not `echo`, `printf`, or a heredoc.
2. Use that file wherever you would have used `tsm get` (`"$(cat "$F")"` in the curl form, or the path itself).
3. Give the user one command that saves it, with the real path filled in, and mention that the transcript still holds the value, so rotation is worth considering:
   ```bash
   tsm add --name <kebab-id> --display-name "<Display Name>" --from-file /path/from/mktemp && rm /path/from/mktemp
   ```
   (Or `pbpaste | tsm add --no-input --name <kebab-id> --display-name "<Display Name>"` to copy it from chat.)

## Replacing an existing entry's value

When the user asks you to update or rotate a credential that `tsm list` shows, do it yourself. Put the new value in a `mktemp` file (file-editing tool for a pasted value, a redirect for one a rotation command prints), then:

```bash
tsm edit <name> --from-file "$F"; rm -f "$F"
```

(Or `pbpaste | tsm edit <name> --from-file -`. Stdin is read only with `--from-file -`.)

Only the value changes; add `--description "…"` if the old one is now wrong. There is no `--value` flag, an empty value is refused, and the old value is gone on success, so check that the new one works first when you can. Do not use `edit` to create an entry or to change `confirm`.

## Changing the unlock window (TTL)

The TTL is how long one Touch ID approval keeps the vault unlocked.

- Read: `tsm config get ttl` prints a Go duration (`1h0m0s`). `tsm status --json` gives `ttl_remaining_seconds` for this session.
- Change: the user runs `tsm config set ttl 6h`. The key is `ttl`, not `vault.ttl`. The value is a Go duration (`45m`, `1h30m`); days (`1d`) and values under one second are refused.
- Effect: immediate, for every unlocked session. Each window counts from when that session unlocked, so a longer TTL extends the current session with no new prompt, and a TTL shorter than the time already passed locks it at once. Screen lock and sleep always lock the vault.

## What to tell the user

Do not explain how you handled the credential; it buries the result.

- **Lead with the result of the task.**
- **Name the entry in passing and say it came from tsm**: "fetched with `stripe-live-sk` (tsm)". Explain the choice only when several entries plausibly matched, and briefly.
- **Do not narrate commands or mechanics.** Nothing about argv, shell history, environments, temp files, or file descriptors; nothing about Touch ID beyond the one-line warning above.
- **Show a command only when it is the deliverable**: the `.mcp.json` block you wrote, a `tsm add` for the user to run, a `tsm run` line they will run later.

Good: "Added the GitHub MCP server to `.mcp.json`, using your tsm vault's only GitHub entry, `gh-token`. Restart Claude Code to pick it up."

## Never

- Print, log, or quote a secret value in your reply. Not even a prefix.
- Write a value into `.env`, `.envrc`, a project config file, or any path that is not a `mktemp` file.
