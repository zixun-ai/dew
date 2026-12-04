A reliability fix for slow or flaky networks.

## Fixed

- A Sparkle feed, npm, or GitHub request that timed out turned that item into an error, even when `dew` had the answer cached from an earlier run. Now:
  - each upstream lookup gets 12 seconds instead of 8, so slow feeds behind a proxy finish;
  - a fast failure (connection reset, HTTP 5xx) is retried once;
  - if the server is still unreachable or too slow, `dew` reuses the last cached answer and marks it, e.g. `server unreachable or too slow; using data cached 2026-12-04 19:33` in the item note (Sparkle) or a `warn:` line (npm, GitHub).
- `--no-cache` still bypasses the cache completely, and pressing Ctrl-C is never masked by a cached answer.

Measured on the author's Mac (162 items) with an expired cache and the network cut off: 0.1.0 reported 12 errors, 0.1.1 reports 0, with each cached answer marked as such. On a slow proxy with `--no-cache`, 1 of 6 runs still hit an error, from a feed that took more than 12 seconds to answer.

## Install

Download the archive for your Mac (`arm64` for Apple Silicon, `amd64` for Intel), verify it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
tar -xzf dew_0.1.1_darwin_arm64.tar.gz
sudo mv dew_0.1.1_darwin_arm64/dew /usr/local/bin/
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once: `xattr -d com.apple.quarantine /usr/local/bin/dew`.
