Faster checks: `dew check` and `dew doctor` wait on the network less often and read Homebrew's cask data in a fraction of the time.

## Changed

- **Cached answers stay fresh for an hour instead of five minutes.** Update feeds, GitHub and npm lookups, and `mas outdated` are reused for an hour, so running `dew check` again soon after no longer waits on the slowest feed (up to 12 seconds). Once an hour has passed, dew asks the server whether anything changed, as before. `mas outdated` is still rechecked as soon as your App Store apps change, and `--no-cache` skips all caches.
- **Matching apps to Homebrew casks is about 3.5× faster and uses a fifth of the memory.** dew used to parse all ~7,600 casks in Homebrew's local data to match the apps you have installed. It now uses Homebrew's index to parse only the casks that mention one of your apps' bundle IDs: about 25 ms and 10 MB instead of 87 ms and 50 MB. Matches are unchanged: every bundle ID in the current Homebrew catalog resolves to the same cask as before.

## Install

```bash
brew install zixun-ai/tap/dew   # or: brew upgrade dew
```

If Homebrew says the tap is not trusted, run `brew trust --formula zixun-ai/tap/dew` first.

Or download the archive for your Mac (`arm64` for Apple Silicon, `amd64` for Intel), verify it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
tar -xzf dew_0.1.6_darwin_arm64.tar.gz
sudo mv dew_0.1.6_darwin_arm64/dew /usr/local/bin/
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once: `xattr -d com.apple.quarantine /usr/local/bin/dew`.
