# Changelog

All notable changes to this distribution are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project uses
[semantic versioning](https://semver.org/).

This file is the **source of truth for release notes**. The release workflow
takes the section whose heading matches the pushed tag (`## [0.8.1]` for
`v0.8.1`) and uses it as the GitHub Release body. A tag with no matching section
fails the release job — deliberately: a release without a changelog is not a
finished release.

## [Unreleased]

Nothing yet.

## [0.11.6] - 2027-01-02

### Added

- **Enhanced safety mode (增强安全模式) for Claude Code auto mode — two independent
  switches, both off by default, in the `claudecode` module.** Stored in `state.json`
  under `enhanced_safety` (same mechanism as `classifier_naked` /
  `classifier_override`), configurable with `newgate safety` and the web card
  "Enhanced safety mode". With both switches off (and naked off) the response hook is
  not claimed at all: behavior is byte-identical to 0.11.5.
  - `rules` (default off) — static command rule scan of `tool_use` commands (Bash
    `input.command` and other shell-executing tools), pure rules, no LLM, no new
    dependencies. Built-in rules: `fork-bomb` (shell function fork bombs with arbitrary
    names/whitespace, perl/python/ruby/node fork loops), `rm-rf` (any flag
    combination/order, `--recursive --force`, `/bin/rm`, `busybox rm`, sudo/env/xargs
    wrappers, quotes/backslash/`$IFS`/simple variables/`$(…)`/backticks/`sh -c`/`eval`/
    `find -exec`; recursive+force always hits regardless of target, plain `rm -f` /
    `rm -r` do not), `mkfs`, `dd-disk` (`of=/dev/sd*` etc.), `redirect-disk`
    (`> /dev/sd*` etc.), `chmod-root-recursive` (`chmod -R 777 /`). Rules can be
    disabled individually (`newgate safety rule <name> off`, `disabled_rules`) and extra
    regex rules added (`newgate safety extra add <name> <regex>`, `extra_rules`). A hit
    rewrites that tool_use verdict to `evaluated / flagged` (the user is asked; `-p`
    denies) regardless of the upstream verdict and even with naked on, and logs
    `enhanced safety: command rule matched: <rule> <tool_use_id> cmd='…'`.
  - `llm_review` (default off) — LLM second review of the response's tool_use blocks
    through the existing local gateway forwarding path (`/a/claude/v1/messages`, routed
    by `claude-bg` to `classifier_override`, e.g. `smt-deepseek/deepseek-flash`, or the
    light tier; thinking disabled; no new dependency). ALL tool_use blocks of one
    response go in ONE batched request that returns per-id verdicts (one request per
    response). Model block → `evaluated / flagged`; model safe → keep the upstream
    verdict; an upstream `flagged` is never rewritten back to `not_flagged` (naked
    cannot bypass); timeout/error/unparseable/missing id → conservative `flagged`. Each
    tool_use id is judged at most once (in-process cache). Logs per-id verdict with
    latency (ms): `enhanced safety: llm review <id>: <flagged|safe> (<ms>ms)`. Timeout
    configurable with `newgate safety timeout <ms>` (default 8000).
  - CLI: `newgate safety [rules on|off | llm on|off | rule <name> on|off | extra … |
    timeout <ms>]`; web card `claudecode.safety`; state field registered via
    confighook. Docs: `docs/05-gateway.md` §4 and `docs/11-troubleshooting.md` §14.
- Tests: rule matcher unit tests (fork-bomb/rm-rf/mkfs/dd/redirect/chmod variants,
  obfuscations, normal commands, per-rule disable and extra regex rules), egress matrix
  tests (streaming/non-streaming/no upstream verdict/naked × rules × LLM review,
  timeout/error conservative flag, batched single request, per-id once cache, upstream
  flagged preserved, naked cannot bypass), forward integration tests through the local
  proxy review path, and real Claude Code 2.1.358 + fake-upstream e2e verification.

### Fixed

- `slots_test.go` now isolates `HOME` and `NVM_DIR` when asserting the "client not
  installed" card lock, so the test no longer fails on a machine where Claude Code is
  installed under the per-user package-manager directories.

## [0.11.5] - 2027-01-02

### Added

- **Claude Code auto mode's server-side safety checks are documented and covered by
  tests.** Claude Code 2.1.345+ sends auto mode's classifier review server-side: the
  main request carries the top-level `safeguards` field paired with the
  `anthropic-beta: dangerous-tool-use-2026-09-03` header, and the verdict returns as
  `safeguard_results` in the final `message_delta` (or at the top level of a
  non-streaming response). newgate already forwards all of it byte-for-byte (only the
  top-level `model` field is rewritten; headers, `metadata.user_id`, SSE events,
  `tool_use` IDs and 4xx bodies pass through unchanged) — tests now pin that contract,
  including `auto_mode_gateway_check_retired` 400s.
- **`newgate naked` now also approves server-side auto mode verdicts, streaming and
  non-streaming.** Previously naked only short-circuited Claude Code's local classifier
  fallback requests; once the upstream runs the server-side check (or after 2027-02-16,
  when the local fallback ends), naked stopped approving anything. With naked on,
  responses to requests carrying a `dangerous_tool_use` safeguard have every verdict
  rewritten to `evaluated / not_flagged`; missing verdicts, missing tool uses and
  non-`available` statuses are completed with a full verdict (non-Claude upstreams never
  return `safeguard_results`), unknown safeguard types are left alone, tool_use IDs stay
  unchanged, and old clients without `safeguards` keep using the local-classifier
  short-circuit. When egress is claimed the upstream's `Content-Length` is dropped and
  identity encoding is requested so the response can be parsed; each rewrite is logged as
  `response rewritten on the way out`.
- Docs: `docs/05-gateway.md` §4, `docs/08-operations.md` §3 and a new
  `docs/11-troubleshooting.md` §14 describe the gateway pass-through requirements and
  how naked behaves on the server-side path.

### Fixed

- **`claude-bg` no longer rewrites requests that carry `safeguards`.** A non-streaming
  auto-mode request asking for the server-side check must reach the upstream unchanged;
  the background plugin now skips its `thinking: disabled` injection for such bodies.

## [0.11.4] - 2026-12-30

### Fixed

- **Picking a concrete model in Claude Code's `/model` picker with `newgate fallback off`
  no longer silently runs on another model.** With fallback off, the active profile was
  pinned for every request; when a session whose active profile was `ds` picked a model
  bound in another profile (e.g. `claude-opus-5-6`, bound in `claude`), the resolver's
  fallback lookup returned `ds`'s mid chain — `smt-deepseek/deepseek-flash` — so the
  user picked Claude and the upstream served DeepSeek, with every log line reporting
  success. Now a concrete model name (the user picked a *model*, not a profile) routes
  to that model's own profile even with fallback off, and when that model has no usable
  candidate the request fails with a 503 naming the model and its profile instead of
  being replaced. Tier requests keep the fallback-off pin to the active profile, and
  explicit `--profile` pins keep their existing semantics. The forward path also
  refuses, loudly, to send a different model than the one resolved.
- The Claude Code launch `modelPicker` rows keep listing every profile's concrete
  models when fallback is off (they are routable again); `--profile` still scopes the
  list to that profile.
- Docs (`04-configuration.md` §6, `05-gateway.md` §3, `07-clients-runtime.md` §2.1,
  `11-troubleshooting.md` §13) now state the fallback-off vs. concrete-model rule.

## [0.11.3] - 2026-12-28

### Fixed

- **With fallback off, the breaker no longer gates requests, so tools can retry.**
  `newgate fallback off` (or a pinned profile with fallback off) leaves no next
  candidate to switch to. The health table used to delist the binding anyway,
  turning the upstream's real 403/5xx into a 503 and rejecting the client's own
  retries (`newgate breaker` showed e.g. `codex-troy/gpt-6.3-astra` half-open).
  While fallback is off, failures are still recorded in the ledger as evidence
  but never trip the breaker, the pre-trip diagnostic is skipped, any existing
  delistings are cleared, and every binding stays admitted — the request goes
  straight to the upstream and returns its real error. With fallback on (the
  default) breaker behavior is unchanged.

## [0.11.2] - 2026-12-23

### Fixed

- **The Claude Code model picker now lists concrete models in Orca's GUI and other
  tools that pass their own `--settings`.** Tools that drive Claude Code (Orca's
  model-catalog probe sends `--settings '{"disableAllHooks":true}'`, Orca GUI
  sessions carry their own settings payload) always pass a `--settings` flag.
  newgate used to give up injecting `skipWebFetchPreflight` and `modelPicker`
  whenever it saw one — only printing a note — so the GUI's model list showed just
  the built-in tier rows while the terminal's `/model` picker (no `--settings`)
  was complete. When the caller's `--settings` is an inline JSON object, newgate
  now **merges** its keys into that object: the caller's explicit keys win, and
  the rest of the arguments stay untouched. Only a non-JSON value (a file path)
  falls back to the conflict note. The launch-settings mechanics moved out of the
  WebFetch file into a shared `modules/claudecode/launchsettings.go`; WebFetch and
  the model picker each own only their own key and switch.

## [0.11.1] - 2026-12-17

### Added

- **Claude Code WebSearch works through every upstream.** Claude Code runs WebSearch as a
  separate `/v1/messages` request whose only tool is the Anthropic server tool
  `web_search_20250305`; most third-party upstreams ignore it and answer plain text, so
  WebSearch silently produced no real results. newgate now recognises that side-query (the
  main-agent request is never touched) and handles it two ways: by default it answers
  locally through a pluggable search backend (Bing RSS, no API key; `newgate websearch
  backend google|serper|tavily|brave` selects a keyed provider via `NEWGATE_WEBSEARCH_*_KEY`),
  returning the canonical Anthropic result blocks so Claude Code renders the links; or, with
  `newgate websearch override provider/model` (e.g. `minimax/MiniMax-M3`, which implements
  `web_search_20250305` natively), it passes the side-query through unchanged to that
  binding, ahead of any profile. `allowed_domains`/`blocked_domains` are honoured, failures
  degrade to a readable "unavailable" result instead of an error, and the switch
  `claudecode.websearch-local` plus `newgate st off claude-websearch` turn it off. Also
  configurable on the Claude Code card in the web UI and shown by `newgate status`.

## [0.11.0] - 2026-12-16

### Added

- **A compact view on the home screen.** The button at the right end of the client tab
  bar hides every concrete provider/model binding; cards keep the tier names (and
  latency), so the screen answers "which profile do I use" without the chain.
- **The WebFetch preflight switch.** Every WebFetch failure behind a third-party
  upstream now has a kill switch: `newgate plugin claudecode.webfetch-preflight off`
  restores the client's own behavior (asking `api.anthropic.com` before each fetch).
- **Pick any configured model from Claude Code's `/model` picker.** Claude Code's
  picker normally knows only its built-in tier rows, so third-party model ids never
  appeared in it. On every launch the launcher now computes the concrete models in the
  current config (profile bindings plus provider-declared `models`, scoped to the
  pinned profile when `--profile` is given), and merges them as `modelPicker` rows into
  the same leading `--settings` payload as `skipWebFetchPreflight` — computed live per
  session, no file written, no daemon restart. Picking a row sends that model name back
  and the proxy resolves it. Independent switch: `newgate plugin claudecode.model-picker off`
  keeps only the built-in rows.
- **Model requests resolve exact, abbreviated, provider-prefixed and fuzzy names.**
  A request's `model` can now be a concrete model name (or an abbreviation) rather than
  only a tier: exact, case-insensitive, separator-normalized, `provider/model`, provider
  alias (`ds`), prefix/suffix (`deepseek`, `6.3-astra`, `sol`), token/substring, and
  fuzzy edit-distance/subsequence (`dsf`, `deepsek`). The matched model goes to the head
  of its tier's chain; a model only declared by a provider's `models` list (not bound in
  any profile) routes directly to that provider. Ambiguous ties fail closed with a 404
  naming the candidates, and every non-exact match is logged (`model … matched …`).

### Fixed

- **"Not installed" in the web console now means the tool is really absent.** The
  check used only the PATH of the process asking, and the daemon inherits whatever
  shell started it — a remote `newgate start` gives it sshd's default PATH, with none
  of the per-user dirs. Clients sitting in `~/.local/bin` or npm's global prefix were
  greyed out while working fine (measured 2026-12-07: claude, opencode). The check now
  also looks in the standard per-user install dirs (`~/.local/bin`, npm's global
  prefix — including the one derived from the node install itself, nvm/fnm/volta,
  bun, pnpm) and in each client's own install dir (`~/.opencode/bin`, `~/.claude/local`);
  our own shim never counts. The daemon the distribution starts now also carries those
  dirs in its PATH, so a client, `npm install` or `git` it launches sees the same
  machine the user does.
- **Claude Code's WebFetch works again behind a third-party upstream.** The tool asks
  `api.anthropic.com/api/web/domain_info` before it fetches a page, that host is hardcoded
  (it ignores `ANTHROPIC_BASE_URL`), and behind this distribution it is either blocked or
  not where you want your browsing history — so every fetch failed with
  `Unable to verify if domain … is safe to fetch`. The launcher now puts
  `--settings '{"skipWebFetchPreflight":true,…}'` **first** in argv when it starts Claude
  Code, which makes the client fetch without that lookup (measured on 2.1.332; with the
  switch on, WebFetch succeeds, with it off the same call fails exactly as before). The
  flag must **lead** argv: repeated `--settings` replace rather than merge, and the
  trailing form is rejected by the client's subcommands. If you already pass your
  own `--settings`, newgate says so instead of silently dropping either one — add
  `"skipWebFetchPreflight": true` to yours. `newgate off claude` still restores everything:
  no file is touched, the flag lives for the length of the launch.

## [0.10.1rc1] - 2026-11-25

### Added

- **Profiles can be scoped to clients.** A profile's KV accepts
  `visible-agents=gemini` (whitelist: only these clients see it) and
  `hidden-agents=gemini` (blacklist: these clients never see it); the JSON form
  is `visible_agents` / `hidden_agents`. Filtering applies to the chain head as
  well, so a profile hidden from a client cannot serve it even as the default —
  an explicit `/p/<name>` is the only way past it, and that is the user's own
  words. `newgate profiles visible:<agents>` / `hidden:<agents>` sets the lists.
  A typical use: an upstream that only speaks one dialect stays out of the other
  clients' chains.

### Fixed

- **One broken profile file no longer stalls the whole system.** When a profile
  fails to parse, the config layer now substitutes its last usable version —
  the newest parseable copy from the write history, or the watcher's previous
  in-memory snapshot — keeps everything else serving, and reports it loudly on
  the watcher's error channel. With nothing to fall back to, the profile is
  absent instead of silently swallowed. `fallback off` also no longer pins a
  chain to a profile that is not in the snapshot, which is what turned a single
  unknown key in the default profile into "no usable candidate" for every agent
  while the config layer reported success.
- The hot-reload log line says "the affected part still serves its last usable
  version" instead of claiming the new configuration failed wholesale, so a
  partial problem and a rejected reload no longer read the same.

## [0.10.0] - 2026-11-25

### Added

- **gemini-cli is a first-class client.** `modules/gemini` registers the
  descriptor (`GOOGLE_GEMINI_BASE_URL` / `GEMINI_API_KEY` / `GEMINI_MODEL`), the
  installer (`npm install --global @google/gemini-cli`) and the facts the
  takeover UI asks for. `newgate on gemini` puts the PATH shim in place; the
  model slot defaults to `heavy`, and `newgate --set-profile <name> --agent
  gemini` decides which chain its tiers resolve through.
- **The gateway speaks the native Gemini API.** `POST
  /v1beta/models/<model>:generateContent` (and `:streamGenerateContent`,
  `:countTokens`) carries the model in the path, not in the body. The data plane
  now reads it from there, routes it like any other model name, and rewrites
  that same path segment per chain step — so a client that names a tier
  (`GEMINI_MODEL=heavy`) gets the profile's real model upstream, exactly as with
  every other client. Streaming is recognized both by action name and `alt=sse`.
- Native-Gemini upstream calls send `x-goog-api-key` alongside the usual
  Authorization header, so a real `generativelanguage.googleapis.com` endpoint
  and an aggregate gateway both authenticate.

### Fixed

- A `/v1beta/...` path no longer loses its `/v1` prefix on the way in. The old
  `TrimPrefix` turned it into `beta/...`, the model never parsed, and the
  request 400ed with "no top-level model" on a body that has no model field to
  begin with.

## [0.9.1] - 2026-11-18

### Changed

- **The kernel now ships no modules.** `rzbdz/newgate` is a framework: the
  component graph, typed capabilities, the process-entry contract, the i18n
  engine, and the tooling. Everything else — the gateway, the breaker, the CLI,
  config, client takeover, locale, plugin manager, the HTTP/styling/view leaf
  libraries — moved here and lives in `modules/` and `lib/` next to the upstream
  patches and client adapters. The split follows the line "the kernel is
  mechanism, the distribution is product".
  - **A spec now names every module it installs, and nothing else.** The
    `disable` key is gone — the kernel has nothing left to disable, and every
    spec that still writes it fails at generation time instead of being
    silently ignored. `dist-hello.json` is the smallest example: `i18n`,
    `entry`, `hello`.
  - The composition root takes two hooks (`app.Options.Trace`,
    `OnAssemblyFailure`) instead of knowing where the product keeps its log.
- **One way to assemble a graph, and the order is part of the declaration.**
  There used to be two: a loader could hand over a frozen start order (the
  build-time "precomputed plan") and get a shortcut, while everything else got
  the runtime topological sort. Both are gone. `Loader.Load()` returns the
  components **in start order**; `component.Resolve` verifies that order and
  never sorts; whoever writes a declaration (the generator, `testkit`, a test
  with its own table) computes it once with `component.Ordered`. The generated
  manifest is now a single table per spec — "the component list" and "the start
  order" can no longer disagree — and a dependency cycle is reported where an
  order is actually computed, i.e. at build time, naming the components.
  - A process installs **one** spec: `Loader.Load()` constructs that spec's
    modules and nothing else (it used to build all five and throw four away on
    every command).

### Added

- **One switch to pause the health table.** A network wobble trips every
  binding at once, and once the link is back they stay out until their cooldown
  expires (up to ten minutes). `newgate plugin breaker off` now admits
  everything immediately and clears what is currently delisted; the table keeps
  counting what fails, so `newgate breaker` still shows it. Turn it back on when
  you know the upstreams are fine (`newgate probe` clears the old verdicts if
  you would rather do that first).
- **One-line install, then one-command setup.** `curl -fsSL …/install.sh | bash`
  puts the static binary in `~/.local/bin/newgate` (verifying the release's
  `SHA256SUMS`, keeping the previous binary as `newgate.prev`). `newgate config`
  is the first-run wizard: pick which clients should go through newgate, type
  one base URL and one key, pick a model from the endpoint's `/models` list (or
  type it), and it writes `providers.json` + `mappings/default.kv` +
  `state.json`, installs the clients that are missing (claude, codex, opencode,
  hermes — each through its own module's installer), takes them over, and starts
  the proxy. Every tier of the bootstrap profile points at that one model, so
  the whole chain works immediately; split the tiers later with `newgate tui`
  or by asking the agent to do it.
  - Re-running it asks only for clients: a machine that already has a usable
    profile is not asked for its base URL again (`--reconfigure` forces it).
  - It never touches clients you did not tick, and it says "not taken over yet"
    (with the `run <client>`-then-`newgate on` line) when a config-mode client
    has not written its config file yet — instead of pretending it was taken over.
  - Without a terminal it writes nothing and prints the manual steps.
- **Installers for Claude Code and OpenCode** (`npm i -g @anthropic-ai/claude-code`,
  `npm i -g opencode-ai`) alongside the existing codex / hermes ones, so
  `newgate <client> -y` and the wizard can install them.
- `install.sh` at the repository root: the one-liner above.
- The **runtime** port grew a second face. `TakeOver` / `Release` / `TakeOverAll`
  / `TakeoverStatus` / `Start` are now on a `runtime-control` capability
  (`runtime.Control`), so a module can do what `newgate on|off|start` do without
  importing the kernel's internals. `newgate start` and the wizard run the same
  implementation; `StartOptions.SkipTakeover` lets the wizard start the proxy
  without taking over clients it was told to leave alone.

### Fixed

- **The macOS binaries build again.** v0.9.0's release job failed on the darwin
  half of the matrix (`undefined: enterRaw` from `lib/term`), so no artifacts
  were published for it — **0.9.0 was never released**; 0.9.1 is the first 0.9.x
  you can download. Everything listed above is in here unchanged.
- CI now **cross-compiles every platform the release ships** before a tag is
  pushed. Until now "it builds" meant linux/amd64: the darwin breakage was
  invisible locally and in CI, and surfaced for the first time on tag day.
- **Claude Code is capped at a 512K context window.** Every injected model name
  used to carry the `[1m]` suffix, and profiles could declare
  `context_window: 1000000`. A long session then grew to 1.01M tokens, the next
  request failed with `400 Input tokens exceed the model context limit`, and
  `/compact` could not rescue it — the compaction request itself carries the
  whole conversation and is over the limit too. Model names are now injected
  bare; the window travels through `CLAUDE_CODE_MAX_CONTEXT_TOKENS` and is
  capped at 512K (auto-compact at 400K), leaving room for newgate's reasoning
  backfill, which can grow a request by about 14%.
- Two newgate daemons on one machine (different `NEWGATE_HOME` and port) no
  longer fight over Hermes' `config.yaml`. Only the daemon the file already
  points at syncs the `/model` list; moving it to another port is an explicit
  `newgate on hermes`.
- **Hermes' `/model` list no longer stops syncing on machines where the
  official installer put a shell wrapper at `~/.local/bin/hermes`.** newgate
  reads the interpreter out of the launcher's shebang to cross-check its YAML
  edits; the wrapper's shebang is `#!/bin/sh`, so a shell was asked to run the
  check script and sat waiting on the inherited terminal. Takeover and the
  background sync both blocked (the timeout path is fail-open, so the only
  visible symptom was a new profile never appearing in `/model`). Only a
  `python*` interpreter is accepted now, and the child never inherits stdin.
- **`newgate upgrade` reported `dev` and refused its own build.** The version
  had stopped reaching `lib/buildinfo` when the kernel stopped knowing the
  distribution, and nobody took over — so every freshly built binary called
  itself `dev` and could not be compared against the running one.

### Kernel

- Bumped to `fb91751`: no module table, no `Precomputed`/runtime sort (the
  start order arrives with the declaration), `policy.Env` lends contributors the
  current config snapshot, and `component.Ordered` verifies the order it just
  computed.

## [0.9.0] - 2026-11-18

**Never released.** The darwin build broke in the release job, so nothing was
published for this version. Its content is in [0.9.1](#091---2026-11-18) above.


## [0.8.2] - 2026-11-04

### Added

- **Hermes Agent support** (`newgate on hermes` / `newgate off hermes`). The
  takeover edits `$HERMES_HOME/config.yaml` (default `~/.hermes`) so the main
  loop, `delegate_task` subagents and every auxiliary task (vision, compression,
  titles, approval, session search, web extract, curator …) go through newgate.
  Two ways of choosing a model live side by side:
  - **follow newgate**: the default model is a tier name (`normal`), and the
    active profile decides which real model serves it;
  - **pick in Hermes**: `/model` lists a `newgate` row (the tiers) and one
    `newgate-<profile>` row per profile, pinned to that profile and listing every
    model it binds as `provider/model`.
- Hermes slots (`model`, `delegation`, `vision`, `compression`, `auxiliary`) are
  set on the new **Hermes** card in the web UI or kept at their defaults
  (normal / mid / vision / mid / light).
- **The `/model` list follows your profiles.** While the daemon runs, a new,
  changed or deleted profile is synced into `config.yaml` within seconds. Only
  newgate's own `providers.newgate*` rows are touched — a model you picked in
  Hermes with `/model … --global` is never reverted. The Hermes gateway re-reads
  the file on every message, so no restart is needed for the list.
- `newgate hermes-gateway [sync|restart]`, a `Hermes` line in `newgate status`,
  and sync / restart buttons on the card. After the first takeover newgate tells
  you when the running Hermes gateway still uses the old upstream for vision, web
  extract and approval (it copies those into its environment at start-up); the
  restart is a graceful `hermes gateway restart`, and it is your call.
- Editing `config.yaml` is byte surgery: only the keys above change, everything
  else stays byte for byte. Before writing, Hermes' own YAML parser must agree
  that the new file equals the old one plus exactly the intended changes;
  otherwise nothing is written. A file Hermes changed in the meantime is not
  overwritten, and an unreadable newgate config leaves the file alone.
- `newgate off hermes` restores key by key: the values newgate wrote go back to
  what they were before the takeover, and anything you changed in Hermes in the
  meantime is kept.

### Changed

- The gateway answers a GET or HEAD without a body (local-server probes such as
  `/api/tags`, `/v1/props`, `/version`) with 404 instead of a 400, and no longer
  counts it as a failure.
- `GET …/v1/models` under a client's URL can be answered by that client's
  module. Hermes uses it: the `newgate` row lists the tiers, each
  `newgate-<profile>` row lists the tiers plus that profile's models, and a
  binding you change in a profile shows up in `/model` right away. Every other
  client gets the same list as before.

### Kernel

- Bumped to `7b84ff2`: the bodyless-probe 404 and the per-client `/models`
  answer (`special.ModelLister`) above.

## [0.8.1] - 2026-11-04

### Added

- **`newgate upgrade` can replace the binary.** It downloads the platform asset
  from a GitHub Release and verifies `SHA256SUMS`, or — on a development machine
  — fetches and runs `build/build.sh` from a local checkout. The mode is chosen
  on first run and can be inspected/changed with `newgate self-update`.
  `newgate upgrade@<tag>` pins a version; `newgate self-update rollback` restores
  the previous binary; the daemon hands its socket over so live sessions survive
  the swap, and a new binary that fails its trial run is rolled back
  automatically.
- **`newgate upgrade` asks before it acts**: separate y/N prompts for the binary
  and for module-owned data (`-y` answers both, `-f` also allows reinstall or a
  downgrade).
- **Updates in the web interface**, shipped as a frontend plugin owned by the
  self-update module. Modules can now register their own UI (slot + contract),
  and the UI itself knows no plugin by name.
- **Model fingerprints** (`newgate verify`): make an upstream produce a short
  numeric fingerprint and compare it with a reference bank; warn when the
  binding's name does not match the model actually being served. The web UI
  gains a fingerprints page, and the model picker shows the last verdict.
- **Dynamic data upgrades**: `newgate upgrade` runs upgrade actions registered by
  modules (today: dynamic data and the fingerprint bank).
- **The model picker asks the provider** what it serves (`modellist`).
- **`newgate nothink on|forever|off`**: a global no-reasoning switch.
- **`ssh-tunnel`**: reach a remote machine's interface over SSH, from the CLI and
  the web UI.
- **Web home mode**: a landing overview of every chain, per-client icons, a fixed
  card order, pin-vs-follow and a fallback switch, themes as a plugin port (three
  ship), and a sidebar grouped by purpose.
- **Per-client profiles in the terminal**: `newgate status`, `newgate tui` and
  `newgate agents` show which profile each client uses, whether it follows the
  default, and which tier each slot resolves to.
- Specs accept a `github` field naming the release repository, so a fork's
  upgrade channel points at the fork.

### Changed

- `newgate --profile=<name>` (and `--preset`) stops at the pinned profile's chain
  head: no silent switch to another profile, even when the pinned profile has no
  usable candidate. Global `newgate fallback off` behaves the same way.

### Fixed

- A model name that is configured but currently unavailable is no longer reported
  as "neither a known tier nor bound in any profile". The request resolves to its
  tier and follows that tier's usable chain; under a pinned profile the 404 says
  the tier has no usable candidate there. (Field report: a circuit-broken
  `deepseek-flash` binding made `--profile=ds` fail with a config-shaped error
  during an upstream outage.)
- A successful `newgate probe` now closes a breaker immediately instead of
  waiting out the 60-second isolation window.
- opencode: the agent identity is part of the base URL again.
- Claude Code: every classifier gate is approved, not only the `<block>` one.
- ssh-tunnel: routes no longer reach past the remote interface; the tunnelled
  page no longer reads the local machine's data; new targets have their fields
  and clickable addresses.
- Web/home: section actions target their own section, card paths are clickable
  again, and the fallback button re-reads its state.
- self-update: tags are kept in source clones; untagged builds are left alone;
  source builds require Go 1.21 or newer; an unreadable source directory means
  release mode.

### Kernel

- Bumped to `627b447`: the resolution/breaker fixes above, plus per-client
  profile support and visible agent environment-variable names.

## [0.8.0] - 2026-09-28

### Added

- **A browser dashboard** on the gateway port: sidebar, tabs and a split view;
  a config workbench whose raw editor updates the controls as you type;
  providers configurable from the page; a breaker table with a per-row test
  button; a log view that only refreshes what it needs; grouped feature
  switches; and a UI that follows the resolved language.
- **Codex support** (kernel client module plus distribution glue): install
  guidance, a dashboard card, and two takeover modes — write tier names, or
  write Codex's own model names and map them back to tiers, with the mapping
  table editable from the page.
- **`arch-diagram`** serves the architecture map at `/arch`; `newgate arch`
  prints the address. The map is generated from a real assembly plus the
  import graph.
- **A public docs site** generated by `tools/sitegen` (hand-written renderer, no
  SSG), with a landing page that embeds the real UI.
- **A `dashboard`-only distribution** (no terminal UI), so "the UI is just a
  module" is exercised by a product spec.
- **Codex × DeepSeek tool crossing** and the DeepSeek `/responses` tail repair.
- Every module describes what it does; every client reports its profile; the
  skeleton module shows how a module carries its own i18n catalog.
- Claude Code: the slot → tier map is configurable (with the raw pane as an
  editor again), the subagent slot keeps its own `inherit`, and the Bash
  classifier's state reaches the web interface.
- Every injected Claude Code model name carries the 1M context marker.

### Changed

- The assembly start order is generated (`distgen`) instead of resolved at
  runtime.

### Fixed

- Dashboard: the favicon (valid SVG at last), stable card order across silent
  refreshes, one writable face per file, the raw pane no longer echoing its own
  reset, a scrolling many-card column, and a check for who is asking.
- Codex × DeepSeek: custom tools are degraded wherever they arrive; the switch
  is actually read.
- Build: say out loud when the kernel commit has not been pushed.

## [0.7.0] - 2026-09-20

### Changed

- **The distribution speaks through its own catalog.** User-visible text moved
  into `modules/i18n/catalogs/zh-Hans.json`; the kernel ships the i18n mechanism
  and the same checker for both repositories. Breaking for anyone carrying
  local patches to strings.

## [0.6.1] - 2026-09-20

### Fixed

- Kernel bump: the daemon no longer guesses its identity from insufficient
  evidence.

## [0.6.0] - 2026-09-20

### Changed

- README rewritten in English.
- Modules moved in from the kernel: the terminal UI, the client modules and
  `configshare` (a product library that is not wired yet). The distribution now
  builds entirely from its own module set.

## [0.5.0] - 2026-09-20

### Fixed

- Product plugins declare their own ordering edges instead of relying on the
  kernel to guess them.

## [0.4.0] - 2026-09-20

### Added

- **Skeleton distributions in one line**: `"disable": ["*"]` turns off every
  kernel module, so a spec can start from the frame plus one module
  (`dist-hello.json` is the live example).

## [0.3.0] - 2026-09-20

### Changed

- **Breaking:** the `go/` layer is flattened. The distribution repository is its
  own Go module; the kernel sits in `core/` as a submodule and a `replace`
  target.

## [0.2.0] - 2026-09-20

### Added

- Multiple specs produce multiple binaries from one build; the `hello` skeleton
  distribution (frame + one module) ships as the minimal example.
- Entry ownership: an invocation must be claimed by exactly one entry, and the
  skeleton spec proves the bare binary still does something.

## [0.1.2] - 2026-09-20

### Changed

- Docs: remove stale wording about the old module flow; document how to download
  a prebuilt binary (including the required `chmod +x`).

## [0.1.1] - 2026-09-20

### Fixed

- Build: resolve relative output paths before changing directory, and follow the
  repository rename.

## [0.1.0] - 2026-09-20

### Added

- The distribution repository takes shape: specs, build script, its own tests,
  and the first external modules (`hello`, `simple-cli`).
