A maintenance release: dew behaves the same as 0.1.4. The project's safety rules are now checked automatically on every change.

## Changed

- **The safety guarantees are now tests.** Every build checks that dew uses only the Go standard library, runs external commands only with a timeout and in their own process group, never deletes directories, contacts no hosts beyond GitHub, npm and each app's own update feed, keeps `dew check` read-only (no `brew update`, no installs), and only opens download pages for Sparkle and GitHub-release apps. A change that breaks one of these now fails CI instead of relying on review.
- **CI runs dew against a real Mac.** Each push builds the binary and checks that `dew check` and `dew doctor` work, that `dew up --all --dry-run` changes nothing on disk, and that every host dew contacts is on the allowed list.
- An external command started without a timeout is now refused instead of being allowed to run unbounded. No current command is affected.

## Install

```bash
brew install zixun-ai/tap/dew   # or: brew upgrade dew
```

If Homebrew says the tap is not trusted, run `brew trust --formula zixun-ai/tap/dew` first.

Or download the archive for your Mac (`arm64` for Apple Silicon, `amd64` for Intel), verify it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
tar -xzf dew_0.1.5_darwin_arm64.tar.gz
sudo mv dew_0.1.5_darwin_arm64/dew /usr/local/bin/
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once: `xattr -d com.apple.quarantine /usr/local/bin/dew`.
