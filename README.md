# Tiny Secrets Manager

`tsm` is a tiny Touch ID-enabled secrets manager for coding agents on macOS.

The traditional heavyweights like 1Password and Bitwarden are architecturally mismatched for coding agents, requiring Touch ID on every credential read, sometimes several times in a row during a single agent turn.
`tsm`'s vault unlocks for individual agent sessions.
It gets your unencrypted credentials off of disk, but requires fewer Touch ID activations and has a configurable TTL.

## Why tsm?

Your coding agent needs credentials to run networked CLIs and make API calls.
Keeping those credentials in plaintext `.env` and JSON files is insecure.
Even in the macOS Keychain, your secrets can be readable by any process running as you.
Official tools have the same problem: [`aws login` keeps your AWS session in a plaintext file](#why-not-aws-login).

A credential gateway like OneCLI makes sense if you have a fleet of agents that should never see your real API keys.
It's a lot of machinery for one developer on one machine.

With `tsm`, you keep your secrets in an encrypted vault file and unlock it for one shell or agent session at a time.
By default, one Touch ID activation gets you 30 minutes of access.
For individual secrets you'd rather approve on every read, there's a `[confirm]` flag.

`tsm` is small enough to audit.
For comparison, Bitwarden is about 1.8 million lines of code.
`tsm` is about 6,800 lines of Go and Swift, not counting tests.

## Install

The prebuilt, Sigstore-signed binary is available for macOS arm64 only.

```bash
bun install -g @tashian/tsm
# or: npm install -g @tashian/tsm
# or: pnpm add -g @tashian/tsm
```

To verify provenance, follow the **Built and signed on GitHub Actions** badge on the [npm package page](https://www.npmjs.com/package/@tashian/tsm) to the workflow run and transparency log entry.
You can also inspect the attestations from the command line:

```bash
npm view @tashian/tsm dist.attestations
```

If you downloaded the tarball from [GitHub Releases](https://github.com/tashian/tsm/releases/latest), run this in the directory containing the tarball:

```bash
gh attestation verify tsm_*_darwin_arm64.tar.gz --repo tashian/tsm
```

## Quick start

```bash
tsm init        # Generate a master key and store it in the Keychain behind Touch ID
tsm unlock      # Authenticate with Touch ID (default TTL: 30m)
tsm status      # See how much time you have left
```

To add your first secret, open the interactive editor:

```bash
tsm add
```

As you type, the `stored as: …` preview shows you the ID you'll use to retrieve the secret.

### Claude Code plugin

In Claude Code, run:

```
/plugin marketplace add tashian/tsm
/plugin install tsm@tsm
```

The plugin ships a `credential-usage` skill that tells Claude to look in your vault before asking you for a credential.

The plugin auto-approves `tsm list`, `tsm get`, `tsm status`, `tsm log`, `tsm lock`, and `tsm unlock`.
Claude Code still asks you to approve `tsm run` each time because it runs whatever command follows `--`.

You don't need a `SessionStart` hook.
The CLI starts the daemon on first use.

### Change the unlock TTL

A longer TTL means fewer prompts during long agent sessions.
A shorter one narrows the window in which a process in your session can read secrets.

```bash
tsm config set ttl 2h
tsm config get ttl
```

Use a Go duration in whole seconds, at least `1s`.
To lock the vault now, run `tsm lock`.

## Add secrets

You can supply the value from a file, stdin, or the interactive editor, never a command-line flag.
Command-line arguments can end up in your shell history or be visible to other processes via interfaces like `/proc/<pid>/cmdline`.
See [How to Handle Secrets on the Command Line](https://smallstep.com/blog/command-line-secrets/).

To require Touch ID every time you read a production key, even when the vault is unlocked, use `--confirm`:

```bash
tsm add --name openai-api-key \
        --display-name "OpenAI API key" \
        --description "Production GPT-4 key" \
        --confirm \
        --tags openai,prod \
        --from-file ~/secrets/openai.txt
```

```
Secret 'OpenAI API key' added (id: openai-api-key).
```

Here's how to pipe a value in on stdin.
The token is fake; don't type a real token into an `echo` command that your shell will save in its history.

```bash
echo "ghp_abc123def456" | tsm add --name github-pat \
                                  --display-name "GitHub PAT" \
                                  --description "Read-only token for private repos" \
                                  --tags github
```

```
Secret 'GitHub PAT' added (id: github-pat).
```

## Find secrets

`tsm list` shows display names first, with the kebab-case ID underneath.
It never shows secret values.

```console
$ tsm list
  OpenAI API key [confirm] (openai, prod)
    id: openai-api-key
    Production GPT-4 key
  GitHub PAT (github)
    id: github-pat
    Read-only token for private repos
```

Use the ID with `tsm get`.
It's also what `tsm` uses to derive environment variable names and identify secrets in the audit log.

Search terms match the ID, display name, description, or tags, ignoring case:

```console
$ tsm list github openai --json | head
[
{"name":"openai-api-key","display_name":"OpenAI API key","description":"Production GPT-4 key","confirm":true,"tags":["openai","prod"],"created":"2026-11-02T18:04:11Z","updated":"2026-12-01T09:30:00Z"},
{"name":"github-pat","display_name":"GitHub PAT","description":"Read-only token for private repos","confirm":false,"tags":["github"],"created":"2026-11-20T16:45:02Z"}
]
```

The `updated` field is absent until you edit the secret.

Use `--tag` to match a whole tag.
Repeat it to require all the specified tags:

```bash
tsm list --tag project:acme --tag prod
```

Use `--since` to find secrets added or changed in a given window.
You can combine either filter with search terms:

```bash
tsm list github --since 15m
```

## Edit secrets

Run `tsm edit github-pat` to open the interactive editor.
If you supply flags, `tsm` changes only the fields you name.

```bash
tsm edit openai-api-key --from-file ~/secrets/openai-new.txt
pbpaste | tsm edit github-pat --from-file - --description "Rotated token"
tsm edit github-pat --tags github,ci --no-confirm
```

Unlike `tsm add`, `tsm edit` only reads a new value from stdin if you specify `--from-file -`.
It refuses an empty value.

## Run a command with a secret

Use `tsm run` to set an environment variable for the child process without setting it in your shell:

```bash
tsm run --env GITHUB_TOKEN=github-pat -- gh pr list
tsm run --env OPENAI_API_KEY=openai-api-key -- openai api models.list
```

You can also wrap MCP server commands in `.mcp.json` with `tsm run` to keep credentials out of that file.

## Retrieve a secret

`tsm get` writes the raw value to stdout but refuses to write to a TTY.
You can pipe it to the clipboard or write it to a file:

```bash
tsm get openai-api-key | pbcopy
tsm get openai-api-key --to-file /tmp/key    # Mode 0600, no trailing newline
```

To make an authenticated request with `curl`, use `-H @file` and your shell's built-in `printf`:

```bash
curl -H @<(printf 'Authorization: Bearer %s\n' "$(tsm get openai-api-key)") \
     https://api.openai.com/v1/models
```

This keeps the key out of shell history and `ps`.
Putting `$(tsm get openai-api-key)` directly inside a `-H "Authorization: Bearer …"` argument would put the key in `curl`'s argument list.

### Output formatters

Formatters also refuse to write to a TTY, so redirect their output:

```bash
tsm get aws-prod --format aws-credential-process > ~/.aws/credentials.json
tsm get pg-prod  --format pgpass                 > ~/.pgpass

# For docker --env-file
ENVFILE=$(mktemp)
tsm get gh-pat --format "env GITHUB_TOKEN" > "$ENVFILE"
```

## AWS without stored keys

`tsm aws` gets temporary AWS credentials through [IAM Roles Anywhere](https://docs.aws.amazon.com/rolesanywhere/latest/userguide/introduction.html).
The private key is in your Mac's Secure Enclave and cannot leave it.
One Touch ID activation starts a session of up to 12 hours.

### Why not `aws login`?

`aws login` keeps your session in plaintext JSON files in [`~/.aws/login/cache`](https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-sign-in.html).
Each file contains:

- Temporary AWS credentials, which the CLI refreshes every 15 minutes.
- A refresh token, which gets new credentials for up to 12 hours after you sign in.
- The private key that the refresh token is bound to. This binding is a protection against a stolen token, but the key is in the same file.

A process that runs as you can copy the file and use your AWS access on a different computer.
There is no Touch ID prompt, and the access is as broad as the login that you used.

| | `aws login` | `tsm aws` |
|---|---|---|
| Long-lived secret | Refresh token and key, in a file | Private key, in the Secure Enclave |
| Session credentials | In a file | In the memory of `tsmd` |
| Who can use a session | All processes that run as you | One terminal or agent session |
| To start a session | Browser | Touch ID |
| Permissions | Those of your login | The `--policy` that you select |

`tsm` does not remove all of the risk.
A process in an approved session can get the session credentials and copy them.
They then work until they expire, up to 12 hours later, so select a narrow policy.

You need a login such as `aws login` to deploy and to renew.
After that, let `tsm` delete its files, or run:

```bash
aws logout --all
```

### Set up

You need the AWS CLI and an AWS login that can manage CloudFormation, IAM, and Roles Anywhere.
Make sure that you can sign in with it again later.
You need it to renew the certificate, and `tsm` cannot replace it.

```bash
tsm aws enroll --region us-west-2
```

A session gets the AWS managed policy `PowerUserAccess`.
It can change or delete almost everything in the account, but it cannot manage IAM users, groups, or policies.
To permit less, add `--policy`, for example `--policy ReadOnlyAccess`.
To change the policy later, run `tsm aws enroll --policy <policy>`.

This command creates the key and a CloudFormation template.
If you have more than one AWS profile, it asks which one to deploy with. Then it shows the account, the policy, and the exact `aws` command.
It changes your AWS account only if you answer Yes.
If you answer No, it prints the commands so that you can run them yourself.

To read the template first, answer No and run `tsm aws template`.
The template is on disk only during the deployment, in a temporary directory.

If the deployment fails, correct the problem and run `tsm aws deploy`.

`tsm` then offers to add this profile to your AWS config file.
It does not change a profile that exists.

Last, `tsm` tests the profile, which needs one Touch ID activation.
It then offers to make `tsm` your default AWS profile, so that `aws` commands do not need `--profile`.
Your current default profile keeps its settings under the name `admin`.
To do this later, run `tsm aws default`.

If `aws login` has sessions on your Mac, `tsm` offers to delete them with `aws logout --all`.

```ini
[profile tsm]
region = us-west-2
credential_process = /path/to/tsm aws credentials
```

To test the profile again:

```bash
aws sts get-caller-identity --profile tsm
```

To use a second account or role, add `--name`, for example `tsm aws enroll --name prod`.

### Set up with an agent

Without a terminal, `tsm aws enroll` does not deploy.
It prints the plan and a command that names the AWS account:

```bash
tsm aws enroll --region us-west-2 --admin-profile admin --json
tsm aws deploy --admin-profile admin --account 123456789012 --write-config
```

`tsm aws deploy` stops if the profile is for a different account.
The plugin does not auto-approve these commands, so Claude Code asks you before it runs them.
Examine the account and the policy before you approve.

### Sessions

An AWS session belongs to one terminal or agent session, as a vault unlock does.
But it is separate from the vault:

- It does not use the vault TTL. It continues until AWS expires it, 12 hours after the start by default.
- To start a shorter session, run `tsm aws unlock --duration 1h` before you use `aws`. The minimum is 15 minutes.
- To make all new sessions shorter, use `tsm aws enroll --duration 1h`. This also sets the maximum for `tsm aws unlock`.
- It continues when the screen locks or the Mac sleeps, so that long agent jobs do not stop.
- `tsm lock` ends it. A restart of `tsmd` also ends it, because `tsmd` keeps sessions only in memory.

`tsm lock` does not revoke credentials that a process already has.
They work until they expire.
This is also true for the previous session if you run `tsm aws unlock --duration` while one is active.

### Renew the certificate

The certificate lasts two years.
`tsm status` shows the date, and tells you when fewer than 30 days remain.
After it expires, `aws` commands fail with a message that tells you to run:

```bash
tsm aws enroll
```

With no flags, this command keeps your settings and updates the same stack.
Use a different AWS login to deploy it, for example `aws login --profile admin`, because the expired profile cannot renew itself.

Do the same if you add or remove a fingerprint.
The key accepts only the fingerprints that were enrolled when you created it.

### If you lose the Mac

From a different computer, delete the CloudFormation stack.
Its name starts with `tsm-`.
This removes the trust anchor and the role.

## Security model

The Go CLI (`tsm`) talks JSON-RPC over a Unix socket to a Swift daemon (`tsmd`) that it starts on demand.
The model is similar to `ssh-agent`.

The vault file is encrypted with AES-GCM.
The master key lives in the macOS Keychain and requires Touch ID to use.
It's in the daemon's RAM only while at least one session is unlocked, and never on disk in cleartext.

### What counts as a session?

Every `tsm` session is scoped to a terminal session, so unlocking `tsm` in one terminal window doesn't allow an attacker in another terminal to access the vault.

Agent harnesses like Claude Code run each command in a fresh process session using `setsid`.
`tsm` walks up to the terminal's session so all of one agent's commands share an unlock.
Separate terminal tabs, SSH logins, and `screen` sessions stay separate.

The vault locks automatically when you lock your screen or your Mac goes to sleep, or when the TTL is reached.

### What if an agent is compromised?

`tsm` isn't a sandbox.
A prompt-injected agent in your unlocked shell can read any secret without `[confirm]`, just as you could.
Don't count on `tsm` to contain anything with debugger or root access, either.

Use `[confirm]` for secrets you want to approve on every read.
Every access goes in the audit log, including reads that didn't require a prompt:

```bash
tsm log             # Last 20 entries
tsm log --tail 50
tsm log --all
```

The goal is deliberate, visible access, not containment of code you've already trusted.

## JSON output

With `--json`, output is indented in a terminal and compact when piped, with one array element per line so `head` shows whole entries.

On failure, `tsm` leaves stdout empty, exits with status 1, and writes the error to stderr.
With `--json`, the error looks like this:

```json
{"error":{"code":-32002,"name":"auth_required","message":"Authentication required"}}
```

The `name` is `vault_locked`, `auth_required`, `secret_not_found`, `auth_unavailable`, `aws_key_unusable`, or a JSON-RPC protocol error.
Errors that don't come from the daemon have only a `message`.

## CI

Don't install `tsm` in CI.
It's local-only and needs the Keychain, Touch ID, and the daemon.

Use the environment variable as the shared interface.
Locally, `tsm run` fills it in.
In CI, your CI secret store fills it in.
Your downstream code never needs to mention `tsm`.

## Try a temporary vault

To experiment without touching your usual vault, point `tsm` at a temporary directory and socket:

```bash
export XDG_DATA_HOME=$(mktemp -d)
export XDG_CONFIG_HOME=$XDG_DATA_HOME
export TSM_AUTH_SOCK=$XDG_DATA_HOME/vault.sock
tsm init
```

The CLI passes these environment variables to the daemon it starts.
Each vault path gets its own Keychain entry.

Close the shell or unset the variables to go back to your usual vault:

```bash
unset XDG_DATA_HOME XDG_CONFIG_HOME TSM_AUTH_SOCK
```

The scratch daemon exits after its idle timeout.

## Build from source

You'll need macOS with Touch ID (Apple Silicon recommended), Go 1.27.5+, and Swift 5.9+ from the Xcode Command Line Tools.
Make sure `~/.local/bin` is on your `$PATH`.

From the repo root:

```bash
# Daemon
cd tsmd
swift test
swift build -c release
cp .build/release/tsmd ~/.local/bin/tsmd
cd ..

# CLI
go test ./...
go build -o ~/.local/bin/tsm .
```

On Apple Silicon, the daemon must stay ad-hoc signed.
`swift build` takes care of this for you.
Don't strip the signature.
