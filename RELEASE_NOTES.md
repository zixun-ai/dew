Three small fixes found in an outside review.

## Fixed

- **Slow feeds now really get 12 seconds.** v0.1.1 gave each Sparkle feed, npm, or GitHub lookup a 12-second budget, but the HTTP client underneath still stopped every request at 10 seconds, and the retry then had only about 2 seconds left. A feed that answers in 10–12 seconds now succeeds instead of falling back to cached data or reporting an error.
- **Apps at a real 1.0.0 are compared again.** v0.1.1 stopped comparing any app whose bundle reported `1`, `1.0` or `1.0.0`, to stop Nutstore (whose app always says `1.0`) from showing an update forever. That also hid updates for genuine 1.0.0 apps, and flagged a matching 1.0.0 as a "version format mismatch". Now an app is treated as a placeholder only when the Homebrew cask is at 2.0 or later; a 1.0.0 app is compared normally against a 1.0.x or 1.x cask.
- **Ctrl-C during `dew up` stops cleanly.** Interrupting a multi-package upgrade printed `failed: context canceled` once for every remaining package and exited 1. `dew up` now stops starting new upgrades, says how many were not started, and exits 130, the same as an interrupted `dew check`.

## Install

```bash
brew install zixun-ai/tap/dew   # or: brew upgrade dew
```

If Homebrew says the tap is not trusted, run `brew trust --formula zixun-ai/tap/dew` first.

Or download the archive for your Mac (`arm64` for Apple Silicon, `amd64` for Intel), verify it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
tar -xzf dew_0.1.3_darwin_arm64.tar.gz
sudo mv dew_0.1.3_darwin_arm64/dew /usr/local/bin/
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once: `xattr -d com.apple.quarantine /usr/local/bin/dew`.
