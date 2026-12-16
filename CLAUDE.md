# CLAUDE.md — CashPilot Desktop

## Overview

Cross-platform desktop app (Wails 2.x + Go + vanilla TypeScript) for deploying and monitoring passive-income and DePIN services via Docker-compatible runtimes.

## Tech Stack

- **Backend**: Go 1.26.x (Wails framework)
- **Frontend**: Vanilla TypeScript + Vite (no UI framework; innerHTML templating, one module per screen in `frontend/src/screens/`)
- **Storage**: SQLite (local state)
- **Runtime**: Docker socket / Podman / managed VM
- **Build**: Wails CLI (`wails build`)

## Development

```bash
wails dev          # hot-reload dev mode
wails build        # production build
go test ./...      # run Go tests
```

## Architecture

- `main.go` / `app.go` — Wails app bootstrap
- `internal/` — core business logic (container management, collectors, state)
- `services/` — service catalog definitions (passive income providers)
- `frontend/` — vanilla TypeScript SPA (communicates via Wails bindings)
- `internal/exchange/` — FX rates (crypto + fiat → display currency) powering the earnings summary
- `fleet_server.go` — worker/mobile heartbeat API (loopback by default). Uses **per-worker fleet keys**: the shared token bootstraps enrollment, then each device gets its own key (issued once as `worker_key`, re-delivered until confirmed) and the shared token is refused for a confirmed device.

## Key Rules

- NEVER hardcode credentials — the credential master key lives in the OS keychain via `internal/config` (`config.MasterKey`, using `github.com/zalando/go-keyring`); credentials are AES-256-GCM-encrypted in `internal/store`. There is no `internal/keyring` package.
- Container operations MUST handle both Docker and Podman runtimes
- All external container images: pinned semver tags, never `:latest`
- SQLite migrations are forward-only (no down migrations)
- Frontend Wails bindings auto-generated — do not edit `frontend/wailsjs/` manually

## The web repository leads, and this one follows

`services/` is vendored from [GeiserX/CashPilot](https://github.com/GeiserX/CashPilot) (`make catalog-sync SRC=../CashPilot`; the Desktop-only deltas live in `catalog-overlay/`). The deploy form (`frontend/src/render/fields.ts`), the deploy validation (`validateRequired` in `internal/services/manager.go`) and the catalog's facts are re-implemented here. So a web PR that touches `services/`, the deploy route in `app/main.py`, the env fields in `app/static/js/app.js` or a guide has a counterpart here, and whoever merges the web PR owns it in the same session:

1. `make catalog-check SRC=../CashPilot`. If a new live image has no pin, resolve its digest into `catalog-overlay/image-pins.yml` first. Then `make catalog-sync SRC=../CashPilot`, review the diff, commit it.
2. Port a behaviour change to `internal/services` and `frontend/src/render`, with its test.
3. Close the standing "Catalog drift" issue once the check passes.

The weekly `catalog-drift.yml` run is the backstop, not the plan: it sees the catalog and never a behaviour change.

## Testing

```bash
go test -race -coverprofile=coverage.out ./...
go tool cover -html=coverage.out
```

### Frontend

`frontend/src/render/` holds the PURE render functions — no DOM, no globals, no
import-time side effects — so a Node harness can import them. `app/` holds what
every screen shares: the state (`store.ts`), the router hooks, the page chrome
and `#app` itself (`shell.ts`), toasts and language. `screens/` holds one module
per screen. `main.ts` keeps startup, navigation, the runtime and onboarding pages.
`app/` and `screens/` touch the document at import, so only the browser build
imports them; `docs/design/ui-structure.md` says how the split was done.

The one shared state in `render/` is the locale in `render/i18n.ts`. It starts as
English, and only `app/language.ts` changes it, with `setLocale`. A check that draws
another language calls `setLocale` itself first.

```bash
cd frontend && npm test        # compiles src/render/ and runs scripts/*_check.mjs
```

The harness drives the real functions against constructed state and asserts on
the HTML they return. **Never assert on the source text** — this repo and its
sibling have both been bitten by tests that matched their own prose, where a
check that a file *contains* a guard passed against a build where the guard was
unreachable.

The rule these exist for: a platform with **no reading** renders as an em dash,
never `0.00`. Showing zero reports a loss that did not happen, most convincingly
to the user whose collector is broken.

To see every screen with invented data, or to prove that a refactor of
`main.ts` changed what no screen draws, draw them in headless Chrome. Run it
before and after the change and diff the `.html` and `.calls.json` files: a pure
move leaves them identical. It does not click buttons, so also read the move
with `git diff --color-moved`.
The target structure and the order of the split are in
`docs/design/ui-structure.md`.

```bash
(cd frontend && npx vite build && CHROME_BIN=/path/to/chrome node scripts/preview_screens.mjs /tmp/screens-before)
# make the change, then:
(cd frontend && npx vite build && CHROME_BIN=/path/to/chrome node scripts/preview_screens.mjs /tmp/screens-after)
diff -r -x '*.png' /tmp/screens-before /tmp/screens-after
```

**Trap: headless Chrome's timers stop on the Catalog view.** While the Catalog is open, `setTimeout` callbacks stop firing in headless Chrome, so any wait that polls with a timer there never ends. The symptom is a DOM check that hangs until its 120 s Chrome timeout and fails with no assertion message. We have not found the cause. The workaround in `scripts/referral_live_dom_check.mjs`: a check only passes through the Catalog, to click a row, and makes its assertions on the setup card or another view. Do the same in any new `*_dom_check.mjs`.

CI runs typecheck → render checks → `vite build` on every PR. Before this, the
frontend was only built during a release, so a broken one reached main and was
found at tag time.

## Build & Release

Tag releases (`v*`) build Linux/macOS/Windows on free GitHub-hosted runners
(`ubuntu-latest`/`ubuntu-24.04-arm`/`macos-latest`/`macos-26-intel`/`windows-latest`/`windows-11-arm`),
one native build per OS and CPU: darwin, linux and windows, each on amd64 and arm64. `cmd/archcheck` refuses a Linux or Windows binary whose header names the wrong CPU. Both macOS builds (Apple silicon and Intel, macOS 12 or newer) are signed with a
Developer ID certificate, notarized and stapled in `desktop-release.yml`; the job fails if any `APPLE_*`
secret is missing, so it never ships unsigned. Windows is signed only if `WINDOWS_SIGN_CERT` is set; Linux is unsigned.

*Generated by [LynxPrompt](https://lynxprompt.com) CLI*


<!-- BEGIN BEADS INTEGRATION v:1 profile:minimal hash:6cd5cc61 -->
## Beads Issue Tracker

This project uses **bd (beads)** for issue tracking. Run `bd prime` to see full workflow context and commands.

### Quick Reference

```bash
bd ready              # Find available work
bd show <id>          # View issue details
bd update <id> --claim  # Claim work
bd close <id>         # Complete work
```

### Rules

- Use `bd` for ALL task tracking — do NOT use TodoWrite, TaskCreate, or markdown TODO lists
- Run `bd prime` for detailed command reference and session close protocol
- Use `bd remember` for persistent knowledge — do NOT use MEMORY.md files

**Architecture in one line:** issues live in a local Dolt DB; sync uses `refs/dolt/data` on your git remote; `.beads/issues.jsonl` is a passive export. See https://github.com/gastownhall/beads/blob/main/docs/SYNC_CONCEPTS.md for details and anti-patterns.

## Agent Context Profiles

The managed Beads block is task-tracking guidance, not permission to override repository, user, or orchestrator instructions.

- **Conservative (default)**: Use `bd` for task tracking. Do not run git commits, git pushes, or Dolt remote sync unless explicitly asked. At handoff, report changed files, validation, and suggested next commands.
- **Minimal**: Keep tool instruction files as pointers to `bd prime`; use the same conservative git policy unless active instructions say otherwise.
- **Team-maintainer**: Only when the repository explicitly opts in, agents may close beads, run quality gates, commit, and push as part of session close. A current "do not commit" or "do not push" instruction still wins.

## Session Completion

This protocol applies when ending a Beads implementation workflow. It is subordinate to explicit user, repository, and orchestrator instructions.

1. **File issues for remaining work** - Create beads for anything that needs follow-up
2. **Run quality gates** (if code changed) - Tests, linters, builds
3. **Update issue status** - Close finished work, update in-progress items
4. **Handle git/sync by active profile**:
   ```bash
   # Conservative/minimal/default: report status and proposed commands; wait for approval.
   git status

   # Team-maintainer opt-in only, unless current instructions forbid it:
   git pull --rebase
   git push
   git status
   ```
5. **Hand off** - Summarize changes, validation, issue status, and any blocked sync/commit/push step

**Critical rules:**
- Explicit user or orchestrator instructions override this Beads block.
- Do not commit or push without clear authority from the active profile or the current user request.
- If a required sync or push is blocked, stop and report the exact command and error.
<!-- END BEADS INTEGRATION -->

## Where the tracker syncs

This repo is public, so its tracker syncs only to the private remote named by `sync.remote` in `.beads/config.yaml`. The block above says sync uses "your git remote". Here that never means this GitHub repo. Don't add it as a Dolt remote and don't push `refs/dolt/*` to it.
