# chromancer

chromancer signs into websites for you. You give it a username and password, it
drives a real browser through the login (two-factor codes and CAPTCHAs included),
and hands back the cookies and tokens so your own code can reuse the session
without a browser. The command-line tool is called `agentbrowser`.

## Why it's different

Most login scripts break the first time a site changes its form, adds a "verify
it's you" step, or shows a CAPTCHA. chromancer doesn't rely on hard-coded steps.
An AI agent looks at the real page and works through the sign-in the way a person
would: it finds and fills the form, clicks past interstitials, types in
verification codes, solves CAPTCHAs, and then checks for itself that the login
actually worked. If it genuinely can't get through, it hands you the live browser
to finish the step, then carries on from where you left off.

Your real password never reaches the AI model. The agent fills secrets through
tools that drop in the actual values at the browser, so credentials stay on your
machine.

## What it does

- Signs in (or signs up) with a username and password you provide.
- Handles two-factor auth: it generates TOTP codes from a seed, or fetches a code
  sent by email or SMS.
- Solves common CAPTCHAs, and only asks a human when it has to.
- Hands back a session bundle (cookies, storage, auth headers, and token expiry)
  that you can replay without a browser.
- Records the whole login as a HAR file, so you can see exactly what happened.
- Can keep exploring the site after login, guided by a prompt you give it.
- Runs as a command-line tool, or as an MCP server another agent can drive.

## Two browser engines

- **Chromium** (the default) for everyday sites.
- **Camoufox**, an anti-detect Firefox, for sites with bot protection.

You can choose the engine per site. See [docs/CAMOUFOX.md](docs/CAMOUFOX.md) for
the Camoufox setup.

## Requirements

Go 1.27 or newer, and Google Chrome or Chromium. If neither browser is installed,
the tool downloads one on first run.

## Quick start

Build the command and start the test lab in the background:

```sh
go build -o bin/agentbrowser ./cmd/agentbrowser
make lab &   # mock apps on http://127.0.0.1:8089
```

Put your credentials in a plain YAML file (default `.workspace/accounts.yaml`,
which is gitignored; override the path with `AGENTBROWSER_CREDS`). Copy
`configs/accounts.example.yaml` and edit it. No encryption key is needed. Values
can be written directly or pulled from the environment with `${...}`:

```yaml
accounts:
  alice:
    target:   http://127.0.0.1:8089/simple/
    username: alice@example.com
    password: 'correct horse'       # or ${ALICE_PASSWORD}
```

Then log in and print the session:

```sh
bin/agentbrowser auth --account alice --login-url http://127.0.0.1:8089/simple/login
bin/agentbrowser export-session --account alice
```

`auth` reads the target from the account entry. The password above is the test
lab's password. (If you prefer the command line, `agentbrowser creds put --target
URL --account NAME --username U --password P` writes the same YAML for you.)

## Usage

Add an account by editing `.workspace/accounts.yaml` (add `totp_seed:` for TOTP
two-factor, `phone:` for SMS), or from the command line:

```sh
agentbrowser creds put --target URL --account NAME --username U --password P
```

Log in. Add `--mode signup` to register a new account, and `--headful` to watch
the browser as it works:

```sh
agentbrowser auth --account NAME --login-url URL                              # agent driver (default)
agentbrowser auth --account NAME --login-url URL --auth-driver deterministic  # older, deprecated flow
```

**The agent driver is the default.** The AI agent runs the whole sign-in: it finds
and fills the form, clears interstitials, enters verification codes, solves
CAPTCHAs, and confirms success itself. It needs a model configured (see below) and
stops early if there isn't one. Your real secrets never reach the model, and the
account-safety deny-list is always enforced.

`--auth-driver deterministic` picks the older rules-first flow, with the agent only
as a fallback. It's deprecated and will be removed in a future release (selecting
it prints a warning), so prefer the agent driver.

Print the saved session, or the full bundle with `--bundle`:

```sh
agentbrowser export-session --account NAME
```

Keep exploring the site after login, or run the MCP server for another agent to
drive:

```sh
agentbrowser crawl --account NAME --prompt "Explore billing and the API keys page"
agentbrowser mcp
```

The crawl is AI-driven: the model chooses each action, and `--prompt` (or
`--prompt-file`) tells it what to focus on. The account-safety deny-list is
enforced in code no matter what the prompt says, and your real secrets never reach
the model — it types `{{account.password}}`-style placeholders that the tool
swaps for the real values.

## Configuration

Everything is set with flags and environment variables; there is no config file.

| Variable | Meaning |
|---|---|
| `AGENTBROWSER_CREDS` | Plaintext accounts YAML (default `<workspace>/accounts.yaml`). See `configs/accounts.example.yaml`. |
| `AGENTBROWSER_KEY` | Optional. base64 of 32 random bytes. When set, the saved session (`session.enc`) and mailbox tokens are encrypted; when unset they are plaintext. Credentials no longer use it. `agentbrowser newkey` prints one; `agentbrowser creds migrate` imports legacy encrypted creds into the YAML. |
| `AGENTBROWSER_WORKSPACE` | Where accounts and saved files live (default `.workspace`). |
| `AGENTBROWSER_BACKEND` | Browser engine: `chromium` (default) or `camoufox` (anti-detect Firefox, Linux + Xvfb — see [docs/CAMOUFOX.md](docs/CAMOUFOX.md)). Pin per host with `AGENTBROWSER_BACKEND_TARGETS="host=camoufox,…"`. |
| `AGENTBROWSER_HEADFUL` | Set to `1` to show the browser window. |
| `AGENTBROWSER_PROXY` | Upstream proxy URL for the browser. |
| `AGENTBROWSER_CHROME` | Path to a specific Chrome or Chromium binary. |
| `AGENTBROWSER_LLM` | Model provider: `mock` (default), `openai`, `anthropic`, `gemini`. |
| `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` / `GEMINI_API_KEY` | Turn on a real model (with its matching `_MODEL` and optional `_BASE_URL`). |
| `AGENTBROWSER_LLM_VISION` | `1`/`0` to force the model's **vision** capability on/off (default: on for `openai`/`anthropic`/`gemini`). Vision enables **visual mode** — the agent escalates to a screenshot + set-of-marks when the DOM can't be read (closed shadow root, canvas, cross-origin iframe), and acts by mark number or coordinate. |
| `AGENTBROWSER_SOLVER_PLUGIN` | Path to an external CAPTCHA solver plugin. |
| `AGENTBROWSER_CAPTCHA_CONFIG` | Path to a YAML file that sets the solver chain. |

A model is only needed as a fallback for when the built-in rules can't find the
login form, so with no API key set, everything still works offline against the
test lab.

## MCP

`agentbrowser mcp` speaks the Model Context Protocol over stdin and stdout, with
these tools:

- `start_auth` and `start_crawl` begin a job and return a job id.
- `get_job` reports progress, or asks for a verification code or a human.
- `resolve_challenge` answers a verification or human-handoff request.
- `cancel_job` stops a job, and `export_session` returns the saved session.

## Development

```sh
make test   # vet and unit tests, with the race detector
make lint   # gofmt, goimports, vet
make lab    # run the mock-app lab
make e2e    # browser tests against the lab (needs Chrome)
```

`agentbrowser eval` benchmarks the login flow against the lab; add `--captcha` to
benchmark the CAPTCHA solver chain.

## Security

A session bundle and the login recording hold live credentials and tokens, so they
are written only inside the workspace and never to the audit log.

- Credentials live in a plaintext YAML you control (`accounts.yaml`, mode `0600`).
- The saved session (`session.enc`) and mailbox tokens are encrypted at rest only
  when `AGENTBROWSER_KEY` is set, and plaintext otherwise.
- Keep the workspace private, and set `AGENTBROWSER_KEY` if you want the session and
  token files encrypted at rest.

## Further reading

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): how it works inside.
- [docs/CAPTCHA.md](docs/CAPTCHA.md): CAPTCHA detection and the solver chain.
- [docs/VERIFICATION.md](docs/VERIFICATION.md): where 2FA codes come from.
- [docs/PLUGINS.md](docs/PLUGINS.md): writing a solver plugin or a verification provider.
