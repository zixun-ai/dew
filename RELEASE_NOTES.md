Faster repeat checks, and results you can trust when something goes wrong.

## Faster

- `mas outdated` asks the App Store for updates and took 3–5 seconds on every run, more than everything else combined once feeds were cached. Its output is now cached for 5 minutes in `~/Library/Caches/dew/mas-outdated.json`. The cache is dropped as soon as `mas list` changes, so an app you update (with `dew up`, the App Store, or anything else) is rechecked on the next run. `--no-cache` bypasses it.
- Measured on the author's Mac (163 items): a repeat `dew check` within 5 minutes went from about 4.1 s to 0.7 s, and `dew up tmux --dry-run` from about 4.9 s to 0.7 s.

## Fixed

- **Interrupted runs no longer look complete.** Pressing Ctrl-C (or sending SIGTERM) during `dew check` or `dew up` used to print a full report, with "context canceled" errors and some updates silently missing, and exit 0. `dew` now prints no report, says the run was interrupted, and exits with status 130. If you script against `dew check --json`, a non-zero status now reliably means "don't trust this output".
- **A failed App Store lookup no longer hides updates.** If `mas outdated` failed (not signed in, offline, timeout), every App Store app was reported as up to date. Those apps now show as `error` with the reason.
- **Timeouts hold even when a tool leaves a background process behind.** If a command `dew` runs started a daemon that kept its output open, `dew` waited for that daemon instead of the timeout (1 second became 8 in testing). It now stops waiting at most 1 second after the command itself ends.

## Install

```bash
brew install zixun-ai/tap/dew   # or: brew upgrade dew
```

If Homebrew says the tap is not trusted, run `brew trust --formula zixun-ai/tap/dew` first.

Or download the archive for your Mac (`arm64` for Apple Silicon, `amd64` for Intel), verify it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
tar -xzf dew_0.1.2_darwin_arm64.tar.gz
sudo mv dew_0.1.2_darwin_arm64/dew /usr/local/bin/
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once: `xattr -d com.apple.quarantine /usr/local/bin/dew`.
