First public release of `dew`, a local-first, zero-telemetry macOS CLI that checks every app and developer tool on your Mac for updates in one read-only pass.

## What's in 0.1.0

- `dew check` reads Homebrew formulae and casks, Mac App Store apps (via `mas`), Sparkle feeds, npm-global AI/dev CLIs, GitHub Releases, and unmanaged `.app` bundles matched by exact bundle ID against Homebrew's local cask data. Duplicates across sources collapse to one row.
- `dew check --json` emits a stable report (`schema_version: 1`) for scripts, cron jobs, and agents.
- `dew up` upgrades only package-manager-owned software (`brew`, `mas`, npm globals) after showing the plan; for other apps it opens the official download page and never overwrites `/Applications/*.app`.
- `dew pin` / `dew unpin` and `dew doctor` (tool status, GitHub rate limit, app coverage, cask data freshness).
- No analytics, no central update database. Network requests go only to each app's own Sparkle feed, `api.github.com`, and `registry.npmjs.org`; `brew` runs with auto-update and analytics disabled.

## Install

Download the archive for your Mac (`arm64` for Apple Silicon, `amd64` for Intel), verify it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
tar -xzf dew_0.1.0_darwin_arm64.tar.gz
sudo mv dew_0.1.0_darwin_arm64/dew /usr/local/bin/
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once: `xattr -d com.apple.quarantine /usr/local/bin/dew`.

## Known limitations

- Apps that update through Google Keystone (e.g. Chrome when not installed via Homebrew) or private vendor channels are only covered when Homebrew's cask data knows them.
- Cask-catalog results are only as fresh as your last `brew update`; `dew doctor` warns when that data is older than 7 days.
- Without a GitHub token (`GITHUB_TOKEN`, `GH_TOKEN`, or `gh auth login`), GitHub's anonymous limit is 60 requests per hour.
- Intel builds are tested in CI on `macos-15-intel`, not on physical Intel hardware.
