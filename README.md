# Dew

`dew` is a local-first, zero-telemetry macOS CLI software update checker and manager written in Go using only the standard library (`CGO_ENABLED=0`, single binary, GPL-3.0).

It checks macOS GUI apps and developer/AI CLI tools in one pass, deduplicates overlapping sources, prints aligned terminal tables, and emits a stable `--json` report (`schema_version: 1`) for scripts, agents, or a future GUI client.

<p align="center">
  <img src="docs/assets/dew-check-hero.png" alt="dew check output showing outdated updates across Mac App Store, Homebrew, Sparkle, and Registry" width="760">
</p>

## What It Checks

| Source | Mechanism | Upgrade Mode (v0.1) |
| --- | --- | --- |
| `mas` | `mas list` + `mas outdated` (skipped if `mas` is not installed) | `auto` (`mas upgrade`) |
| `brew-cask` | `brew info --json=v2 --installed` + `brew outdated --json=v2 --greedy` | `auto` (`brew upgrade --cask`) |
| `brew-formula` | `brew info --json=v2 --installed` + `brew outdated --json=v2 --greedy` | `auto` (`brew upgrade`) |
| `sparkle` | Scans `/Applications` & `~/Applications` `Info.plist` (`bplist00` + XML) and fetches each app's `SUFeedURL` (Sparkle 1 & 2) | `manual` (opens official download/release URL) |
| `registry` | Embedded rules for AI/dev CLIs (`claude`, `codex`, `opencode`, `gemini`, etc.) via npm/GitHub Releases, GitHub Releases `.app` bundles, and generic exact bundle-ID matching against Homebrew's local cask payload (`packages.*.jws.json.payload`) | `auto` for npm-global CLIs; `manual` for standalone apps/binaries |

When the same software appears in multiple sources, `dew` merges duplicates using bundle ID, canonical `.app` path, and binary path under a fixed authority order:

`mas` > `brew-cask` > `brew-formula` > `sparkle` > `registry`

## How Dew Compares

As of December 2026:

| Tool | Kind | What it covers | How Dew differs |
| --- | --- | --- | --- |
| [MacUpdater](https://www.corecode.io/macupdater/) | GUI app | Apps across many sources, backed by the vendor's update database | Development stopped on 2026-01-01, and the vendor keeps its database server running only through 2026-12-31. Dew has no central database: it reads each source directly, so it keeps working without a vendor. |
| [Updatest](https://www.producthunt.com/products/updatest) | GUI app | Homebrew, Mac App Store, Sparkle, Electron, GitHub Releases | The closest feature match, but it is a GUI. Dew is a CLI with a stable `--json` report for scripts, cron jobs, and agents. |
| [Latest](https://github.com/mangerlahn/Latest) | Open-source GUI app | Sparkle and Mac App Store apps | Dew also covers Homebrew, npm-global CLIs, and unmanaged `.app` bundles matched by bundle ID against Homebrew's local cask data. |
| [Topgrade](https://github.com/topgrade-rs/topgrade) | CLI | Runs every installed package manager's update and upgrade steps (`brew update && brew upgrade`, `npm update -g`, `mas`, …) | Topgrade upgrades everything in one go. `dew check` is read-only and never runs `brew update`, so you see what changed first and then upgrade selectively with `dew up`. Topgrade does not check Sparkle or unmanaged apps. |
| `brew outdated --greedy`, `mas outdated`, `npm outdated -g` | CLI | One package manager each | Dew runs these checks together, removes duplicates across sources, and adds Sparkle feeds and unmanaged apps. |

Pick Dew if you work in a terminal, want one read-only answer to "what is out of date on this Mac", or want an agent or script to consume that answer as JSON. Pick a GUI tool if you prefer clicking through updates.

## Install

With Homebrew:

```bash
brew install zixun-ai/tap/dew
```

Recent Homebrew versions only load formulae from third-party taps you trust. If Homebrew says the tap is not trusted, run `brew trust --formula zixun-ai/tap/dew` and install again.

Or download the archive for your Mac from the [Releases](https://github.com/zixun-ai/dew/releases) page (`arm64` for Apple Silicon, `amd64` for Intel), check it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
tar -xzf dew_0.1.4_darwin_arm64.tar.gz
sudo mv dew_0.1.4_darwin_arm64/dew /usr/local/bin/
dew version
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once with `xattr -d com.apple.quarantine /usr/local/bin/dew`.

## Build From Source

Requires Go 1.25+ on macOS. No third-party Go modules are downloaded.

```bash
CGO_ENABLED=0 go build -o ./dew ./cmd/dew
```

Run tests:

```bash
go vet ./...
go test -race ./...
```

## Usage

### `dew check`

Read-only concurrent scan with local HTTP caching under `~/Library/Caches/dew/http/` (5-minute freshness TTL with conditional ETag / Last-Modified revalidation after expiry). Each upstream lookup gets 12 seconds; a fast failure (connection reset, 5xx) is retried once. If a feed or API stays unreachable or too slow, `dew` reuses the last cached answer and says so in the item note or a `warn:` line instead of reporting an error. `mas outdated`, which queries the App Store and takes seconds, is cached for 5 minutes in `~/Library/Caches/dew/mas-outdated.json`; the entry is dropped as soon as `mas list` changes, so an app updated anywhere is rechecked. If `mas outdated` fails, App Store apps show as `error` rather than up to date. Casks that update themselves (`auto_updates`) are compared using the version in the installed app's `Info.plist` once it is newer than what Homebrew recorded, so an app that already updated in-app is not reported outdated forever; if `brew outdated` fails, those casks show as `error`. CLI `--version` probes get 10 seconds and their output is cached in `~/Library/Caches/dew/cli-versions.json`, keyed on the binary's path, size and modification time, so only an upgraded or new CLI is probed again. Outdated Homebrew dependency formulae are folded into one summary line by default; pass `--deps` to expand them. When `stdout` is a TTY, a single-line progress indicator updates on `stderr` and clears before printing results; pipes and `--json` emit nothing to `stderr`. If the scan is interrupted (Ctrl-C or SIGTERM), `dew` prints no report and exits with status 130, so scripts never read a partial result as complete.

```text
$ dew check
Mac App Store (2)
  NAME        SOURCE  VERSION            STATUS
  GarageBand  mas     10.4.12 → 10.4.15  outdated
  iMovie      mas     10.4.3 → 10.4.6    outdated

Homebrew Casks (6)
  NAME              SOURCE               VERSION            STATUS
  1Password CLI     brew-cask            2.32.0 → 2.43.0    outdated
  calibre           brew-cask +registry  9.12.0 → 9.20.0    outdated
  CodexBar          brew-cask +sparkle   0.71.1 → 0.85.0    outdated
  draw.io Desktop   brew-cask +registry  32.6.10 → 32.8.0   outdated · auto_updates
  Google Cloud CLI  brew-cask            561.0.0 → 594.0.1  outdated · auto_updates
  Tailscale         brew-cask +registry  1.104.7 → 1.106.4  outdated · auto_updates

macOS Apps (Sparkle) (2)
  NAME  SOURCE   VERSION          STATUS
  Mole  sparkle  1.12.1 → 1.22.0  manual · edDSA signed
  Rex   sparkle  1.0.0 → 1.0.1    manual · edDSA signed

Registry (Apps & CLIs) (18)
  NAME                SOURCE    VERSION                         STATUS
  ChatGPT             registry  26.1120.50957 → 26.1123.101703  manual · brew cask catalog
  Codex CLI           registry  0.167.0 → 0.174.0               outdated · npm global
  Gemini CLI          registry  0.40.0 → 0.72.0                 outdated · npm global
  Google Chrome       registry  158.0.8127.37 → 158.0.8127.108  manual · brew cask catalog
  OpenCode            registry  1.18.32 → 1.19.6                outdated · npm global
  Visual Studio Code  registry  1.148.0 → 1.149.0               manual
  Zotero              registry  9.0.6 → 10.0.9                  manual · brew cask catalog
  ...

Homebrew Formulae (64)
  NAME      SOURCE                  VERSION           STATUS
  ffmpeg    brew-formula            8.1.2_1 → 9.1     outdated
  gh        brew-formula +registry  2.95.0 → 2.106.1  outdated
  go        brew-formula            1.25.6 → 1.27.4   outdated
  starship  brew-formula            1.24.2 → 1.27.0   outdated
  tmux      brew-formula            3.6a → 3.8        outdated
  ...
  + 53 dependency formulae outdated (run 'dew check --deps' to expand)

Scanned 163 items, 92 outdated
```

Flags:

- `--json`: emit structured JSON (`schema_version: 1`, includes all items and `is_dependency`)
- `--deps`: expand outdated dependency Homebrew formulae in table output
- `--include-prerelease`: include beta, rc, nightly, and preview versions
- `--no-cache`: bypass the local caches entirely (HTTP: no TTL, no ETag revalidation, no stale fallback; `mas outdated` and CLI `--version` probes always run)

### `dew up`

Previews the exact upgrade plan before executing anything. Pass `--dry-run` to inspect without making changes, or `--yes` to skip confirmation.

- `dew up --all` selects only what `dew` upgrades itself (Homebrew, App Store, npm globals) and says how many manual items it skipped; add `--include-manual` to also open their download pages, or name a manual item to include just that one. Pinned items are listed as skipped.
- All selected casks are upgraded by one `brew upgrade --cask …` call and all formulae by one `brew upgrade …` call (with `HOMEBREW_NO_AUTO_UPDATE=1`), so Homebrew fetches them in parallel. The plan lists the exact commands.
- Upgrades run with your terminal attached, so a `.pkg` cask that needs `sudo` can ask for your password. Pressing Ctrl-C stops the running command and the rest of the plan (exit status 130).
- CLIs installed globally with pnpm, bun or yarn stay manual, with the matching upgrade command as a hint, so `npm install -g` never installs a second copy.

```text
$ ./dew up codexbar Mole opencode --dry-run
Upgrade Plan
  NAME      SOURCE     VERSION           MODE    ACTION
  CodexBar  brew-cask  0.71.1 → 0.85.0   auto    brew upgrade --cask codexbar
  Mole      sparkle    1.12.1 → 1.22.0   manual  open https://mole.fit/Mole-1.22.0.dmg
  OpenCode  registry   1.18.32 → 1.19.6  auto    npm install -g opencode-ai@latest

Safety note: v0.1 never overwrites /Applications/*.app; manual items only open official download/release links or print upgrade commands.

Dry run complete — no changes were made.
```

### `dew pin` / `dew unpin`

Freeze software names, package IDs, or bundle IDs in `~/.config/dew/config.toml` so `dew up` skips them.

```bash
dew pin CodexBar
dew pin              # list currently pinned entries
dew unpin CodexBar
```

### `dew doctor`

Inspects local tools (`brew`, `mas`, `npm`), GitHub API rate-limit quota (reusing `GITHUB_TOKEN`, `GH_TOKEN`, or `gh auth token`), `/Applications` plist readability and coverage (each bundle counted once, under its most authoritative source, so the numbers add up to the total; including ambiguous multi-cask bundle-ID matches), local Homebrew cask payload freshness (warns if older than 7 days to run `brew update` manually), and local cache/config state.

```text
$ ./dew doctor
Dew Doctor

Tools
  ✓ brew       Homebrew 7.0.18
  ! mas        not installed (8 App Store apps detected; run 'brew install mas')
  ✓ npm        v11.6.0

GitHub API
  ✓ authenticated via gh auth token (5000/5000 remaining, resets 18:32:21)

Applications Coverage
  ✓ scanned 53 bundles: 5 brew-cask, 6 sparkle, 27 registry, 8 app-store, 1 apple-builtin, 0 ambiguous, 6 unrecognized
  ✓ no permission errors reading /Applications Info.plist
  ...

Local State
  ✓ config     ~/.config/dew/config.toml (0 pinned)
  ✓ http cache ~/Library/Caches/dew/http (15 entries, 1.6 MiB)
```

## JSON Contract (`schema_version: 1`)

```json
{
  "schema_version": 1,
  "generated_at": "2026-12-04T10:12:00Z",
  "summary": {
    "scanned": 149,
    "outdated": 89,
    "up_to_date": 60,
    "pinned": 0,
    "errors": 0
  },
  "items": [
    {
      "id": "brew-cask:codexbar",
      "name": "CodexBar",
      "source": "brew-cask",
      "secondary_sources": ["sparkle"],
      "package_id": "codexbar",
      "bundle_id": "com.steipete.codexbar",
      "app_path": "/Applications/CodexBar.app",
      "current_version": "0.71.1",
      "latest_version": "0.85.0",
      "current_build": "163",
      "status": "outdated",
      "pinned": false,
      "upgrade_mode": "auto"
    }
  ],
  "providers": [
    {
      "source": "mas",
      "available": false,
      "skipped": "mas CLI not found (install via 'brew install mas' to check App Store updates)",
      "duration_ms": 0
    }
  ]
}
```

Fields are additive-only under `schema_version: 1`. Homebrew dependency formulae include `"is_dependency": true`.

## Safety and Privacy Guarantees

- **Zero telemetry**: no analytics or crash-reporting SDKs. Outbound HTTP requests are limited to each app's own `SUFeedURL`, `api.github.com`, and `registry.npmjs.org`. Local `brew` invocations pass `HOMEBREW_NO_AUTO_UPDATE=1`, `HOMEBREW_NO_ENV_HINTS=1`, and `HOMEBREW_NO_ANALYTICS=1`.
- **Read-only `dew check`**: never modifies installed apps or package manager state.
- **No direct `.app` overwrites (v0.1)**: `dew up` never deletes or overwrites `/Applications/*.app`. For Sparkle and GitHub Releases apps, it validates `http(s)` URLs and opens the official download/release page.
- **Process-group isolation**: every external subprocess runs via `internal/execx` with `Setpgid: true` and an explicit timeout; cancellation kills `-pgid` to prevent orphan processes.

## Measured Performance

Measured on Apple Silicon macOS (`darwin/arm64`), Go 1.25.6, Homebrew 7.0.18, behind a local HTTPS proxy with authenticated `gh` token (`n = 10` runs per condition, 153 scanned items):

| Snapshot | Cold Cache Median (`n=10`) | Warm Cache Median (`n=10`) | Warm Breakdown |
| --- | ---: | ---: | --- |
| Before Phase 3 (no TTL, serial `brew` & CLI probes) | 2,275.2 ms (`min 1,919.6`, `p90 3,750.2`) | 2,095.0 ms (`min 1,759.5`, `p90 2,942.0`) | `brew-cask` 1,043 ms, `sparkle` 1,336.5 ms, `registry` 2,052 ms |
| After Phase 3 (5m TTL, parallel `brew` & CLI/HTTP) | 1,969.5 ms (`min 1,347.0`, `p90 3,543.0`) | 666.3 ms (`min 633.9`, `p90 684.5`) | `brew-cask` 645 ms, `registry` 511 ms, `sparkle` 13 ms (**3.14x faster**) |

## License

[GPL-3.0](LICENSE)
