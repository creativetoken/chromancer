# chromancer

chromancer signs into websites for you. Give it a username and password; it drives
a real browser through the login (two-factor codes and CAPTCHAs included) and hands
back the cookies and tokens so your code can reuse the session without a browser.
The command is `agentbrowser`.

## Why it's different

Hard-coded login scripts break the moment a site changes its form, adds a "verify
it's you" step, or shows a CAPTCHA. chromancer uses an AI agent instead: it reads
the real page and works through the sign-in like a person would — fills the form,
clears interstitials, enters verification codes, solves CAPTCHAs, and confirms it
actually logged in. If it gets stuck, it hands you the live browser to finish the
step, then carries on.

Your password never reaches the model. The agent fills secrets through tools that
inject the real values at the browser, so credentials stay on your machine.

## What it does

- Signs in or signs up with credentials you provide.
- Handles two-factor auth: TOTP from a seed, or codes sent by email or SMS.
- Solves common CAPTCHAs, asking a human only when it must.
- Returns a replayable session bundle: cookies, storage, auth headers, token expiry.
- Records the whole login as a HAR file.
- Can keep exploring the site after login, guided by a prompt.
- Runs as a CLI or an MCP server.

## Browser engines

**Chromium** (default) for everyday sites, or **Camoufox** (anti-detect Firefox)
for sites with bot protection. Choose per site — see [docs/CAMOUFOX.md](docs/CAMOUFOX.md).

## Requirements

Go 1.27+ and Chrome or Chromium (downloaded automatically on first run if missing).

## Quick start

```sh
go build -o bin/agentbrowser ./cmd/agentbrowser
make lab &   # mock test apps on http://127.0.0.1:8089
```

Put credentials in `.workspace/accounts.yaml` (gitignored; copy
`configs/accounts.example.yaml`). No encryption key needed. Values can be literal
or `${ENV}` references:

```yaml
accounts:
  alice:
    target:   http://127.0.0.1:8089/simple/
    username: alice@example.com
    password: 'correct horse'       # or ${ALICE_PASSWORD}
```

Log in, then print the session:

```sh
bin/agentbrowser auth --account alice --login-url http://127.0.0.1:8089/simple/login
bin/agentbrowser export-session --account alice
```

## Usage

```sh
# Add an account (or just edit accounts.yaml; add totp_seed: or phone: for 2FA)
agentbrowser creds put --target URL --account NAME --username U --password P

# Log in  (--mode signup to register, --headful to watch the browser)
agentbrowser auth --account NAME --login-url URL

# Print the saved session  (--bundle for the full bundle)
agentbrowser export-session --account NAME

# Keep exploring after login, or run as an MCP server
agentbrowser crawl --account NAME --prompt "Explore billing and API keys"
agentbrowser mcp
```

The AI agent runs the whole sign-in and needs a model configured (see below); it
stops early if none is set. Your real secrets never reach the model, and an
account-safety deny-list is always enforced in code, whatever a prompt says. (The
older `--auth-driver deterministic` rules-first flow is deprecated and will be
removed.)

## Configuration

Flags and environment variables only; there is no config file.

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

With no API key set, everything still works offline against the test lab — the
model is only a fallback for finding a login form the built-in rules miss.

## MCP

`agentbrowser mcp` speaks the Model Context Protocol over stdin and stdout:

- `start_auth` / `start_crawl` — begin a job and return a job id.
- `get_job` — report progress, or ask for a verification code or a human.
- `resolve_challenge` — answer a verification or human-handoff request.
- `cancel_job` / `export_session` — stop a job / return the saved session.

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
- The session (`session.enc`) and mailbox tokens are encrypted at rest only when
  `AGENTBROWSER_KEY` is set, and plaintext otherwise.
- Keep the workspace private, and set `AGENTBROWSER_KEY` if you want those files
  encrypted at rest.

## Further reading

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): how it works inside.
- [docs/CAPTCHA.md](docs/CAPTCHA.md): CAPTCHA detection and the solver chain.
- [docs/VERIFICATION.md](docs/VERIFICATION.md): where 2FA codes come from.
- [docs/PLUGINS.md](docs/PLUGINS.md): writing a solver plugin or a verification provider.
