# AGENTS.md — Dew

Dew (`dew`) is a local-first, zero-telemetry macOS CLI software update manager written in pure Go (stdlib only, zero CGO, single binary, GPL-3.0).

## Build & Test Commands

```bash
go build -o ./dew ./cmd/dew
go test ./...
go test -race ./...
go vet ./...
```

Run against the local macOS machine (read-only):

```bash
./dew check
./dew check --json
./dew doctor
```

## Directory Boundaries

- `cmd/dew/` — Thin CLI entry point (signal context + exit code only; no business logic).
- `internal/cli/` — Subcommand routing (`check`, `up`, `pin`, `unpin`, `doctor`) and terminal/JSON formatting.
- `internal/model/` — Canonical JSON-serializable domain structs (`CheckReport`, `Item`, `ProviderDiag`, `UpgradeAction`). Keep `--json` schema stable (`schema_version: 1`).
- `internal/execx/` — Process-group isolated subprocess runner (`Setpgid: true`, `context.WithTimeout`, kills `-pgid` on cancel/timeout). ALL external commands (`brew`, `mas`, `gh`, `open`, `sw_vers`, CLI `--version` probes) MUST go through `execx`.
- `internal/version/` — Mixed macOS version parsing and comparison (SemVer, `v` prefix, `short (build)`, date versions, prerelease precedence, Sparkle short+build comparison, app-vs-cask short+build comparison).
- `internal/cache/` — Local HTTP cache under `~/Library/Caches/dew/http/` (5-minute freshness TTL + conditional ETag / Last-Modified validation; one retry on fast failures; stale-copy fallback marked in notes when a server is unreachable; `--no-cache` bypasses all of it). The `mas` provider separately caches `mas outdated` output in `~/Library/Caches/dew/mas-outdated.json` (same 5-minute TTL, keyed on the `mas list` output, never written on failure).
- `internal/config/` — Read/write `~/.config/dew/config.toml` (pinned software names/IDs).
- `internal/appscan/` — Single-pass `/Applications` and `~/Applications` scanner with pure-Go binary (`bplist00`) + XML `Info.plist` decoder and `_MASReceipt` detection.
- `internal/provider/` — `Provider` interface, concurrent `Engine`, cross-source deduplication, local Homebrew cask payload matcher (`caskcatalog.go`), and concrete providers (`brew`, `sparkle`, `mas`, `registry` + embedded `rules.json`).
- `internal/testdata/` — Static fixture files for Brew JSON, Sparkle XML, Homebrew cask payload/index, and deduplication unit tests.

## Core Invariants & Prohibitions

1. **Zero telemetry**: Never add analytics, crash reporting, or third-party endpoints. Network requests are strictly limited to each app's `SUFeedURL`, GitHub API, npm registry, and local package managers.
2. **No orphan processes**: Never call `os/exec.Command` directly in providers or CLI; always use `internal/execx` with an explicit timeout context.
3. **Read-only `dew check`**: `dew check` must never mutate installed software or run `brew update` (always pass `HOMEBREW_NO_AUTO_UPDATE=1`, `HOMEBREW_NO_ENV_HINTS=1`, and `HOMEBREW_NO_ANALYTICS=1`). Unmanaged `.app` catalog lookups read Homebrew's local `packages.*.jws.json.payload` + `.index` directly (zero subprocesses, zero network) using exact bundle-ID matching only (never fuzzy name matching); multi-cask collisions apply 3 ordered artifact disambiguation rules and leave unresolved apps unbound (surfaced in `dew doctor`). When local apps are newer than the cask catalog, report `up_to_date` with a note, and warn in `dew doctor` when payload `generated_at` is older than 7 days so the user can run `brew update` manually.
4. **Safe upgrade boundary (v0.1)**: Only auto-upgrade managed packages (`brew`, `mas`, explicit npm global packages). NEVER `rm -rf` or overwrite `/Applications/*.app` for Sparkle / GitHub Releases apps; v0.1 may only display download/checksum info or open the official URL.
5. **Cross-source deduplication**: Never emit duplicate items for the same app across `mas`, `brew-cask`, `sparkle`, or `registry`. Authority order: `mas` > `brew-cask`/`brew-formula` > `sparkle` > `registry`.
6. **Zero external dependencies / minimal footprint**: Prefer Go standard library; keep v0.1 concise (soft target 5,200 non-test Go LOC, hard cap 6,000 LOC; never compress or squash readable Go code to meet line counts) with no SQLite, SwiftUI, self-update, cloud sync, i18n, or Electron.
