package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"dew/internal/appscan"
	"dew/internal/cache"
	"dew/internal/config"
	"dew/internal/execx"
	"dew/internal/model"
	"dew/internal/provider"
)

type doctorReport struct {
	BrewOK           bool
	BrewVersion      string
	MASOK            bool
	MASVersion       string
	NPMOK            bool
	NPMVersion       string
	GHOK             bool
	GHTokenSource    string
	GHTokenInvalid   bool
	RateLimit        int
	RateRemaining    int
	RateResetAt      time.Time
	RateErr          string
	TotalApps        int
	BrewCaskApps     int
	SparkleApps      int
	RegistryApps     int
	MASReceiptApps   int
	PermErrorApps    []appscan.AppBundle
	ParseErrorApps   []appscan.AppBundle
	UnrecognizedApps []appscan.AppBundle
	AppleBuiltinApps int
	PinnedCount      int
	CacheEntries     int
	CacheBytes       int64
}

func runDoctor(ctx context.Context, args []string, configPath string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stderr, `Usage: dew doctor

Check local package managers (brew, mas, npm), GitHub API rate-limit status,
/Applications bundle coverage and plist permissions, and local config/cache state.
`)
		return 0
	}
	if len(args) > 0 {
		fmt.Fprintf(stderr, "dew doctor: unexpected argument %q\n", args[0])
		return 2
	}
	renderDoctor(stdout, collectDoctor(ctx, configPath), ansi{enabled: isTTY(stdout)})
	return 0
}

func probeTool(ctx context.Context, name string, args ...string) (bool, string) {
	if _, ok := execx.LookPath(name); !ok {
		return false, ""
	}
	if len(args) == 0 {
		return true, ""
	}
	if res, err := execx.Run(ctx, execx.Options{Timeout: 4 * time.Second}, name, args...); err == nil {
		return true, firstLine(string(res.Stdout))
	}
	return true, ""
}

func collectDoctor(ctx context.Context, configPath string) doctorReport {
	var rep doctorReport

	rep.BrewOK, rep.BrewVersion = probeTool(ctx, "brew", "--version")
	rep.MASOK, rep.MASVersion = probeTool(ctx, "mas", "version")
	if ok, v := probeTool(ctx, "npm", "--version"); ok {
		rep.NPMOK = true
		if v != "" {
			rep.NPMVersion = "v" + v
		}
	}
	rep.GHOK, _ = probeTool(ctx, "gh")

	token, tokSrc := provider.ResolveGitHubToken(ctx)
	rep.GHTokenSource = tokSrc
	checkGitHubRateLimit(ctx, cache.New("", 8*time.Second), token, &rep)

	apps := appscan.Scan(appscan.DefaultDirs())
	rep.TotalApps = len(apps)

	brewBundleIDs := make(map[string]bool)
	brewAppPaths := make(map[string]bool)
	if rep.BrewOK {
		for _, it := range provider.NewBrewProvider().Check(ctx, provider.Options{Apps: apps}).Items {
			if it.Source != model.SourceBrewCask {
				continue
			}
			if it.BundleID != "" {
				brewBundleIDs[strings.ToLower(it.BundleID)] = true
			}
			if it.AppPath != "" {
				brewAppPaths[strings.ToLower(appscan.CanonicalPath(it.AppPath))] = true
			}
		}
	}

	regBundleIDs := provider.RegistryBundleIDs()

	for _, app := range apps {
		if app.PermissionErr != "" {
			rep.PermErrorApps = append(rep.PermErrorApps, app)
		} else if app.ParseErr != "" {
			rep.ParseErrorApps = append(rep.ParseErrorApps, app)
		}

		isMAS := app.HasMASReceipt
		isBrew := (app.BundleID != "" && brewBundleIDs[strings.ToLower(app.BundleID)]) ||
			brewAppPaths[strings.ToLower(app.CanonicalPath)]
		isSparkle := app.SUFeedURL != ""
		isRegistry := !isMAS && !isBrew && !isSparkle && app.BundleID != "" && regBundleIDs[strings.ToLower(app.BundleID)]

		if isMAS {
			rep.MASReceiptApps++
		}
		if isBrew {
			rep.BrewCaskApps++
		}
		if isSparkle {
			rep.SparkleApps++
		}
		if isRegistry {
			rep.RegistryApps++
		}
		if !isMAS && !isBrew && !isSparkle && !isRegistry {
			if strings.HasPrefix(strings.ToLower(app.BundleID), "com.apple.") {
				rep.AppleBuiltinApps++
				continue
			}
			rep.UnrecognizedApps = append(rep.UnrecognizedApps, app)
		}
	}

	slices.SortFunc(rep.UnrecognizedApps, func(a, b appscan.AppBundle) int {
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	if cfg, err := config.Load(configPath); err == nil {
		rep.PinnedCount = len(cfg.Pinned)
	}
	rep.CacheEntries, rep.CacheBytes = inspectCacheDir(cache.DefaultDir())
	return rep
}

func checkGitHubRateLimit(ctx context.Context, client *cache.Client, token string, rep *doctorReport) {
	headers := map[string]string{"Accept": "application/vnd.github+json"}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}

	res, err := client.Get(ctx, "https://api.github.com/rate_limit", headers, true)
	if err != nil && res.StatusCode == http.StatusUnauthorized && token != "" {
		rep.GHTokenInvalid = true
		delete(headers, "Authorization")
		res, err = client.Get(ctx, "https://api.github.com/rate_limit", headers, true)
	}
	if err != nil {
		rep.RateErr = err.Error()
		return
	}

	var payload struct {
		Resources struct {
			Core struct {
				Limit     int   `json:"limit"`
				Remaining int   `json:"remaining"`
				Reset     int64 `json:"reset"`
			} `json:"core"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(res.Body, &payload); err != nil {
		rep.RateErr = fmt.Sprintf("decode rate_limit: %v", err)
		return
	}
	core := payload.Resources.Core
	rep.RateLimit, rep.RateRemaining = core.Limit, core.Remaining
	if core.Reset > 0 {
		rep.RateResetAt = time.Unix(core.Reset, 0)
	}
}

func renderDoctor(w io.Writer, r doctorReport, c ansi) {
	okMark, warnMark, errMark := c.green("✓"), c.yellow("!"), c.red("✗")

	fmt.Fprintln(w, c.bold("Dew Doctor"))

	fmt.Fprintf(w, "\n%s\n", c.bold("Tools"))
	if r.BrewOK {
		fmt.Fprintf(w, "  %s brew       %s\n", okMark, r.BrewVersion)
	} else {
		fmt.Fprintf(w, "  %s brew       not found\n", warnMark)
	}
	if r.MASOK {
		fmt.Fprintf(w, "  %s mas        %s\n", okMark, r.MASVersion)
	} else {
		hint := "not installed (install via 'brew install mas')"
		if r.MASReceiptApps > 0 {
			hint = fmt.Sprintf("not installed (%d App Store apps detected; run 'brew install mas')", r.MASReceiptApps)
		}
		fmt.Fprintf(w, "  %s mas        %s\n", warnMark, hint)
	}
	if r.NPMOK {
		fmt.Fprintf(w, "  %s npm        %s\n", okMark, r.NPMVersion)
	} else {
		fmt.Fprintf(w, "  %s npm        not found (npm global CLI upgrades unavailable)\n", warnMark)
	}

	fmt.Fprintf(w, "\n%s\n", c.bold("GitHub API"))
	switch {
	case r.RateErr != "":
		fmt.Fprintf(w, "  %s rate limit check failed: %s\n", errMark, r.RateErr)
	case r.GHTokenInvalid:
		fmt.Fprintf(w, "  %s token from %s is invalid (401); fell back to anonymous (%d/%d remaining)\n",
			warnMark, r.GHTokenSource, r.RateRemaining, r.RateLimit)
		fmt.Fprintf(w, "    %s\n", c.dim("Fix: run 'gh auth refresh' or export GITHUB_TOKEN=<pat>"))
	case r.GHTokenSource != "":
		fmt.Fprintf(w, "  %s authenticated via %s (%d/%d remaining, resets %s)\n",
			okMark, r.GHTokenSource, r.RateRemaining, r.RateLimit, formatResetTime(r.RateResetAt))
	default:
		mark := okMark
		if r.RateRemaining < 15 {
			mark = warnMark
		}
		fmt.Fprintf(w, "  %s anonymous (%d/%d remaining, resets %s)\n",
			mark, r.RateRemaining, r.RateLimit, formatResetTime(r.RateResetAt))
		tip := "Tip: set GITHUB_TOKEN to raise limit to 5000/hr"
		if r.GHOK {
			tip = "Tip: run 'gh auth login' or set GITHUB_TOKEN to raise limit to 5000/hr"
		}
		fmt.Fprintf(w, "    %s\n", c.dim(tip))
	}

	fmt.Fprintf(w, "\n%s\n", c.bold("Applications Coverage"))
	fmt.Fprintf(w, "  %s scanned %d bundles: %d brew-cask, %d sparkle, %d registry, %d app-store, %d apple-builtin, %d unrecognized\n",
		okMark, r.TotalApps, r.BrewCaskApps, r.SparkleApps, r.RegistryApps, r.MASReceiptApps, r.AppleBuiltinApps, len(r.UnrecognizedApps))

	if len(r.PermErrorApps) > 0 {
		fmt.Fprintf(w, "  %s permission denied reading Info.plist (%d):\n", errMark, len(r.PermErrorApps))
		for _, a := range r.PermErrorApps {
			fmt.Fprintf(w, "    - %s (%s)\n", a.Path, a.PermissionErr)
		}
	} else {
		fmt.Fprintf(w, "  %s no permission errors reading /Applications Info.plist\n", okMark)
	}
	if len(r.ParseErrorApps) > 0 {
		fmt.Fprintf(w, "  %s unreadable/malformed Info.plist (%d):\n", warnMark, len(r.ParseErrorApps))
		for _, a := range r.ParseErrorApps {
			fmt.Fprintf(w, "    - %s (%s)\n", a.Path, a.ParseErr)
		}
	}
	if len(r.UnrecognizedApps) > 0 {
		fmt.Fprintf(w, "  %s unrecognized third-party apps (%d, no brew-cask / sparkle / registry / App Store receipt):\n",
			warnMark, len(r.UnrecognizedApps))
		for _, a := range r.UnrecognizedApps {
			fmt.Fprintf(w, "    - %s %s %s\n", a.Name, c.dim(cmp.Or(a.ShortVersion, a.BuildVersion)), c.dim("("+a.BundleID+")"))
		}
	}

	fmt.Fprintf(w, "\n%s\n", c.bold("Local State"))
	fmt.Fprintf(w, "  %s config     %s (%d pinned)\n", okMark, config.DefaultPath(), r.PinnedCount)
	fmt.Fprintf(w, "  %s http cache %s (%d entries, %s)\n", okMark, cache.DefaultDir(), r.CacheEntries, humanBytes(r.CacheBytes))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

func formatResetTime(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.Local().Format("15:04:05")
}

func inspectCacheDir(dir string) (count int, totalBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			count++
			totalBytes += fi.Size()
		}
	}
	return count, totalBytes
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
