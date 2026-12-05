Safer `dew up --all`, correct versions for apps that update themselves, and fewer false errors.

## Changed

- **`dew up --all` only runs what `dew` upgrades itself.** It used to include every manual item too, which opened one browser tab or download per item (17 on the author's Mac). Manual items are now skipped with a count; pass `--include-manual` to open their download pages, or name one (`dew up QGIS`) to include just that item. Pinned items are listed as skipped, as they already were for named upgrades.
- **Homebrew upgrades are batched.** All selected casks go through one `brew upgrade --cask …` call and all formulae through one `brew upgrade …` call, so Homebrew downloads in parallel and does not auto-update between packages (`HOMEBREW_NO_AUTO_UPDATE=1`, matching the index `dew check` read). The plan shows the exact commands: on the author's Mac, 75 separate commands became 7.
- **Installers that need `sudo` can ask for your password.** Upgrades now run with your terminal attached and in the terminal's foreground, so a `.pkg` cask can prompt instead of hanging until the 10-minute timeout. Ctrl-C stops the running command, cleans up anything it left behind, and stops the rest of the plan (exit status 130).

## Fixed

- **Apps that updated in-app are no longer reported outdated forever.** For casks like Tailscale or draw.io, Homebrew keeps the version it installed (e.g. 1.98.5) after the app updates itself. `dew` now reads the installed app's version (1.104.7) when it is newer and reliably comparable, and reports the app up to date once it has caught up with the cask, noting `updated in-app; brew records <old>`. Placeholder versions such as `1.0` are not trusted.
- **A failed `brew outdated` no longer hides cask updates.** Self-updating casks then always looked up to date; they now show as `error` ("update status unknown").
- **Slow-starting CLIs are probed reliably.** The `--version` probe timeout went from 4 to 10 seconds (a cold `claude --version` could exceed 4), and results are cached in `~/Library/Caches/dew/cli-versions.json`, keyed on the binary's path, size and modification time. Failures are never cached; `--no-cache` bypasses it.
- **CLIs installed with pnpm, bun or yarn are not "upgraded" with npm.** They stay manual with the right command as a hint (e.g. `pnpm add -g opencode-ai@latest`), instead of `npm install -g` installing a second copy.
- `dew doctor` counts each app once, so the coverage numbers add up to the total, and lists ambiguous matches; it also no longer runs `brew outdated` just to list installed casks.
- A malformed binary `Info.plist` could crash the whole scan through an integer overflow; it is now rejected as unreadable.
- Smaller fixes: "1 error" instead of "1 errors"; pinned names containing `]` parse correctly; arguments after `--` are no longer treated as flags.

## Install

```bash
brew install zixun-ai/tap/dew   # or: brew upgrade dew
```

If Homebrew says the tap is not trusted, run `brew trust --formula zixun-ai/tap/dew` first.

Or download the archive for your Mac (`arm64` for Apple Silicon, `amd64` for Intel), verify it against `checksums.txt`, and put `dew` on your `PATH`:

```bash
shasum -a 256 -c checksums.txt --ignore-missing
tar -xzf dew_0.1.4_darwin_arm64.tar.gz
sudo mv dew_0.1.4_darwin_arm64/dew /usr/local/bin/
```

The binary is not signed or notarized. If you downloaded it with a browser, clear the quarantine flag once: `xattr -d com.apple.quarantine /usr/local/bin/dew`.
