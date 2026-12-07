package provider

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"dew/internal/appscan"
	"dew/internal/cache"
	"dew/internal/execx"
	"dew/internal/model"
	"dew/internal/version"
)

//go:embed rules.json
var embeddedRulesJSON []byte

var defaultVersionRe = regexp.MustCompile(`v?(\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?)`)

type githubAuth struct {
	token  string
	source string
}

type detectedCLI struct {
	rule    RegistryRule
	binPath string
}

type detectedApp struct {
	rule RegistryRule
	app  appscan.AppBundle
}

type RegistryRule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Binary       string   `json:"binary,omitempty"`
	BundleID     string   `json:"bundle_id,omitempty"`
	VersionArgs  []string `json:"version_args,omitempty"`
	VersionRegex string   `json:"version_regex,omitempty"`
	Upstream     string   `json:"upstream"` // "npm" | "github_release"
	Package      string   `json:"package,omitempty"`
	Repo         string   `json:"repo,omitempty"`
	UpgradeHint  string   `json:"upgrade_hint,omitempty"`
}

type RegistryProvider struct {
	Client       *cache.Client
	Rules        []RegistryRule
	Timeout      time.Duration
	NPMBaseURL   string
	GitHubAPIURL string
	BrewCacheDir string
	// VersionCacheDir holds cli-versions.json, the cached `--version` probe output; "" disables it.
	VersionCacheDir string
	LoadCatalogFunc func() CaskCatalog
	LookPathFunc    func(string) (string, bool)
	RunFunc         func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewRegistryProvider(c *cache.Client) *RegistryProvider {
	if c == nil {
		c = cache.New("", 0)
	}
	rules, _ := LoadEmbeddedRules()
	return &RegistryProvider{
		Client:          c,
		Rules:           rules,
		Timeout:         feedTimeout,
		NPMBaseURL:      "https://registry.npmjs.org",
		GitHubAPIURL:    "https://api.github.com",
		VersionCacheDir: filepath.Dir(cache.DefaultDir()),
		LookPathFunc:    execx.LookPath,
		RunFunc:         execx.Run,
	}
}

func LoadEmbeddedRules() ([]RegistryRule, error) {
	var rules []RegistryRule
	return rules, json.Unmarshal(embeddedRulesJSON, &rules)
}

func RegistryBundleIDs() map[string]bool {
	rules, _ := LoadEmbeddedRules()
	m := make(map[string]bool, len(rules))
	for _, r := range rules {
		if r.BundleID != "" {
			m[strings.ToLower(r.BundleID)] = true
		}
	}
	return m
}

func (p *RegistryProvider) Name() model.Source { return model.SourceRegistry }

func (p *RegistryProvider) Check(ctx context.Context, opts Options) (res Result) {
	start := time.Now()
	res = Result{Source: model.SourceRegistry, Available: true}
	defer func() { res.Duration = time.Since(start) }()

	lookPath := resolveLookPath(p.LookPathFunc)
	appByBundle := make(map[string]appscan.AppBundle, len(opts.Apps))
	for _, a := range opts.Apps {
		if a.BundleID != "" && !a.HasMASReceipt && a.SUFeedURL == "" {
			appByBundle[strings.ToLower(a.BundleID)] = a
		}
	}

	var (
		foundCLIs    []detectedCLI
		foundApps    []detectedApp
		claimedBinds = make(map[string]bool)
		needGH       bool
	)
	for _, r := range p.Rules {
		if r.Binary != "" {
			if bin, ok := lookPath(r.Binary); ok {
				foundCLIs = append(foundCLIs, detectedCLI{rule: r, binPath: bin})
				needGH = needGH || r.Upstream == "github_release"
			}
			continue
		}
		if bid := strings.ToLower(r.BundleID); bid != "" {
			if app, ok := appByBundle[bid]; ok {
				foundApps = append(foundApps, detectedApp{rule: r, app: app})
				claimedBinds[bid] = true
				needGH = needGH || r.Upstream == "github_release"
			}
		}
	}

	var catalogApps []appscan.AppBundle
	for bid, app := range appByBundle {
		if !claimedBinds[bid] && !strings.HasPrefix(bid, "com.apple.") {
			catalogApps = append(catalogApps, app)
		}
	}
	if len(foundCLIs) == 0 && len(foundApps) == 0 && len(catalogApps) == 0 {
		return res
	}

	var ghAuth githubAuth
	if needGH {
		ghAuth.token, ghAuth.source = ResolveGitHubToken(ctx)
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		items    = make([]model.Item, 0, len(foundCLIs)+len(foundApps)+len(catalogApps))
		warnings []string
		sem      = make(chan struct{}, 12)
	)

	// Generic bundle-ID matching against local Homebrew payload runs concurrently with HTTP checks.
	if len(catalogApps) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if cat := p.loadCatalog(catalogApps); cat.Available {
				var matched []model.Item
				for _, app := range catalogApps {
					if cc, _, ok := cat.Resolve(app); ok {
						if it, ok := buildCatalogAppItem(app, cc, opts.IncludePrerelease); ok {
							matched = append(matched, it)
						}
					}
				}
				mu.Lock()
				items = append(items, matched...)
				mu.Unlock()
			}
		}()
	}

	runTask := func(fn func() (model.Item, string)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			it, warn := fn()
			mu.Lock()
			items = append(items, it)
			if warn != "" {
				warnings = append(warnings, warn)
			}
			mu.Unlock()
		}()
	}
	probes := loadCLIProbeCache(p.VersionCacheDir, opts.NoCache)
	for _, d := range foundCLIs {
		det := d
		runTask(func() (model.Item, string) {
			return p.checkOneCLI(ctx, det.rule, det.binPath, opts, ghAuth, probes)
		})
	}
	for _, d := range foundApps {
		det := d
		runTask(func() (model.Item, string) {
			return p.checkOneApp(ctx, det.rule, det.app, opts, ghAuth)
		})
	}
	wg.Wait()
	if ctx.Err() == nil {
		probes.save()
	}

	res.Items = items
	res.Warnings = dedupStrings(warnings)
	return res
}

func (p *RegistryProvider) loadCatalog(apps []appscan.AppBundle) CaskCatalog {
	if p.LoadCatalogFunc != nil {
		return p.LoadCatalogFunc()
	}
	ids := make([]string, 0, len(apps))
	for _, app := range apps {
		ids = append(ids, app.BundleID)
	}
	return LoadLocalCaskCatalog(p.BrewCacheDir, ids)
}

func buildCatalogAppItem(app appscan.AppBundle, cc CatalogCask, includePre bool) (model.Item, bool) {
	if cc.Version == "" || strings.EqualFold(cc.Version, "latest") {
		return model.Item{}, false
	}
	// Homebrew Cask versions often append ",<build/hash>" metadata; strip for display and comparison.
	latestVer, _, _ := strings.Cut(cc.Version, ",")
	latestVer = strings.TrimSpace(latestVer)
	if latestVer == "" {
		return model.Item{}, false
	}

	cmpVal, displayCur, comparable := version.CompareAppWithCask(app.ShortVersion, app.BuildVersion, latestVer)
	if displayCur == "" {
		return model.Item{}, false
	}

	status := model.StatusUpToDate
	note := "brew cask catalog"
	switch {
	case !comparable:
		note = "brew cask catalog; version format mismatch (cannot compare reliably)"
	case cmpVal > 0:
		note = fmt.Sprintf("brew cask catalog; cask catalog has %s (not newer)", latestVer)
	case cmpVal < 0:
		// Do not suggest a prerelease cask version to a stable local install unless --include-prerelease.
		if !includePre && version.IsPrerelease(latestVer) && !version.IsPrerelease(displayCur) {
			status = model.StatusUpToDate
		} else {
			status = model.StatusOutdated
		}
	}

	return model.Item{
		ID:             "registry:" + cc.Token,
		Name:           app.Name,
		Source:         model.SourceRegistry,
		PackageID:      cc.Token,
		BundleID:       app.BundleID,
		AppPath:        app.Path,
		CurrentVersion: displayCur,
		LatestVersion:  latestVer,
		CurrentBuild:   app.BuildVersion,
		Status:         status,
		UpgradeMode:    model.UpgradeManual,
		ReleaseURL:     cc.Homepage,
		UpgradeHint:    cc.Homepage,
		Note:           note,
	}, true
}

func (p *RegistryProvider) checkOneApp(
	ctx context.Context,
	rule RegistryRule,
	app appscan.AppBundle,
	opts Options,
	ghAuth githubAuth,
) (model.Item, string) {
	curVer := cmp.Or(app.ShortVersion, app.BuildVersion)
	item := model.Item{
		ID:             "registry:" + rule.ID,
		Name:           cmp.Or(rule.Name, app.Name),
		Source:         model.SourceRegistry,
		BundleID:       app.BundleID,
		AppPath:        app.Path,
		CurrentVersion: curVer,
		CurrentBuild:   app.BuildVersion,
		UpgradeMode:    model.UpgradeManual,
		UpgradeHint:    rule.UpgradeHint,
	}
	if curVer == "" {
		item.Status = model.StatusError
		item.Error = "missing app version in Info.plist"
		return item, ""
	}
	reqCtx, cancel := context.WithTimeout(ctx, resolveTimeout(p.Timeout, feedTimeout))
	defer cancel()
	latestVer, releaseURL, warn, err := p.fetchGitHubLatest(
		reqCtx, rule.Repo, rule.VersionRegex, opts.IncludePrerelease, opts.NoCache, ghAuth,
	)
	return finalizeRegistryItem(item, curVer, latestVer, releaseURL, err), warn
}

func (p *RegistryProvider) checkOneCLI(
	ctx context.Context,
	rule RegistryRule,
	binPath string,
	opts Options,
	ghAuth githubAuth,
	probes *cliProbeCache,
) (model.Item, string) {
	resolvedBin := binPath
	if realPath, err := filepath.EvalSymlinks(binPath); err == nil {
		resolvedBin = realPath
	}
	item := model.Item{
		ID:          "registry:" + rule.ID,
		Name:        rule.Name,
		Source:      model.SourceRegistry,
		PackageID:   cmp.Or(rule.Package, rule.Binary),
		BinaryPath:  resolvedBin,
		UpgradeHint: rule.UpgradeHint,
		UpgradeMode: model.UpgradeManual,
	}
	// Only auto-upgrade npm CLIs whose resolved binary lives inside npm's global node_modules
	// for that package; pnpm, bun and yarn globals stay manual with their own upgrade command.
	if rule.Upstream == "npm" {
		switch owner, hint := globalCLIOwner(resolvedBin, rule.Package); owner {
		case "npm":
			item.UpgradeMode, item.Note = model.UpgradeAuto, "npm global"
		case "pnpm", "bun", "yarn":
			item.Note, item.UpgradeHint = owner+" global", hint
		}
	}

	// Run local --version probe and upstream HTTP fetch concurrently to hide slow Node CLI startup.
	output, cached := probes.lookup(resolvedBin)
	var (
		vRes                        execx.Result
		vErr, err                   error
		latestVer, releaseURL, warn string
		wg                          sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		if !cached {
			vRes, vErr = resolveRunner(p.RunFunc)(ctx, execx.Options{Timeout: cliProbeTimeout}, binPath, rule.VersionArgs...)
		}
	}()
	go func() {
		defer wg.Done()
		reqCtx, cancel := context.WithTimeout(ctx, resolveTimeout(p.Timeout, feedTimeout))
		defer cancel()
		switch rule.Upstream {
		case "npm":
			latestVer, releaseURL, warn, err = p.fetchNPMLatest(reqCtx, rule.Package, opts.IncludePrerelease, opts.NoCache)
		case "github_release":
			latestVer, releaseURL, warn, err = p.fetchGitHubLatest(
				reqCtx, rule.Repo, "", opts.IncludePrerelease, opts.NoCache, ghAuth,
			)
		default:
			err = fmt.Errorf("unknown upstream %q", rule.Upstream)
		}
	}()
	wg.Wait()

	if !cached {
		output = strings.TrimSpace(string(vRes.Stdout) + "\n" + string(vRes.Stderr))
	}
	curVer := extractVersion(output, rule.VersionRegex)
	if !cached && vErr == nil && curVer != "" {
		probes.store(resolvedBin, output)
	}
	if curVer == "" {
		item.Status = model.StatusError
		item.Error = "could not parse version from CLI output"
		if vErr != nil {
			item.Error = fmt.Sprintf("version probe failed: %v", vErr)
		}
		return item, warn
	}
	item.CurrentVersion = curVer
	return finalizeRegistryItem(item, curVer, latestVer, releaseURL, err), warn
}

// cliProbeTimeout bounds one `--version` probe. Cold starts of Node-based CLIs (or a
// first launch after an update) can take several seconds; warm ones answer in well under one.
const cliProbeTimeout = 10 * time.Second

func finalizeRegistryItem(item model.Item, curVer, latestVer, releaseURL string, err error) model.Item {
	if err != nil {
		item.Status, item.Error = model.StatusError, err.Error()
		return item
	}
	item.LatestVersion, item.ReleaseURL, item.Status = latestVer, releaseURL, model.StatusUpToDate
	if version.Compare(curVer, latestVer) < 0 {
		item.Status = model.StatusOutdated
	}
	return item
}

func (p *RegistryProvider) fetchNPMLatest(
	ctx context.Context,
	pkg string,
	includePre, noCache bool,
) (string, string, string, error) {
	base := strings.TrimRight(cmp.Or(p.NPMBaseURL, "https://registry.npmjs.org"), "/")
	// Use the tiny dist-tags endpoint (~100B instead of multi-MiB packument).
	endpoint := base + "/-/package/" + url.PathEscape(pkg) + "/dist-tags"

	res, err := p.Client.Get(ctx, endpoint, map[string]string{"Accept": "application/json"}, noCache)
	if err != nil {
		return "", "", "", fmt.Errorf("npm registry: %w", err)
	}
	warn := ""
	if res.Stale {
		warn = fmt.Sprintf("npm %s: %s", pkg, staleNote(res.FetchedAt))
	}

	var distTags map[string]string
	if err := json.Unmarshal(res.Body, &distTags); err != nil {
		return "", "", "", fmt.Errorf("decode npm dist-tags: %w", err)
	}

	best := distTags["latest"]
	if includePre {
		for _, v := range distTags {
			if best == "" || version.Compare(best, v) < 0 {
				best = v
			}
		}
	}
	if best == "" {
		return "", "", "", fmt.Errorf("npm package %s has no latest dist-tag", pkg)
	}
	return best, "https://www.npmjs.com/package/" + pkg, warn, nil
}

func (p *RegistryProvider) fetchGitHubLatest(
	ctx context.Context,
	repo, tagPattern string,
	includePre, noCache bool,
	auth githubAuth,
) (string, string, string, error) {
	base := strings.TrimRight(cmp.Or(p.GitHubAPIURL, "https://api.github.com"), "/")
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", base, repo)
	if includePre {
		endpoint = fmt.Sprintf("%s/repos/%s/releases?per_page=10", base, repo)
	}

	headers := map[string]string{"Accept": "application/vnd.github+json"}
	if auth.token != "" {
		headers["Authorization"] = "Bearer " + auth.token
	}

	res, err := p.Client.Get(ctx, endpoint, headers, noCache)
	warn := ""
	if err != nil && res.StatusCode == http.StatusUnauthorized && auth.token != "" {
		// Retry anonymously when a stale local gh token fails auth.
		delete(headers, "Authorization")
		warn = fmt.Sprintf("GitHub token from %s rejected (401); retried anonymously", auth.source)
		res, err = p.Client.Get(ctx, endpoint, headers, noCache)
	}
	if err != nil {
		if res.StatusCode == http.StatusForbidden && res.Header.Get("X-RateLimit-Remaining") == "0" {
			return "", "", warn, fmt.Errorf("GitHub API rate limit exceeded (set GITHUB_TOKEN or run 'gh auth login')")
		}
		return "", "", warn, fmt.Errorf("github releases: %w", err)
	}
	if res.Stale {
		warn = joinNote(warn, fmt.Sprintf("github %s: %s", repo, staleNote(res.FetchedAt)))
	}

	type ghRelease struct {
		TagName    string `json:"tag_name"`
		HTMLURL    string `json:"html_url"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}

	var best ghRelease
	if !includePre {
		if err := json.Unmarshal(res.Body, &best); err != nil {
			return "", "", warn, fmt.Errorf("decode github release: %w", err)
		}
	} else {
		var rels []ghRelease
		if err := json.Unmarshal(res.Body, &rels); err != nil {
			return "", "", warn, fmt.Errorf("decode github releases: %w", err)
		}
		for _, r := range rels {
			if r.Draft || r.TagName == "" {
				continue
			}
			if best.TagName == "" {
				best = r
				continue
			}
			if version.Compare(normalizeTag(best.TagName, tagPattern), normalizeTag(r.TagName, tagPattern)) < 0 {
				best = r
			}
		}
		if best.TagName == "" {
			return "", "", warn, fmt.Errorf("no releases found for %s", repo)
		}
	}
	return normalizeTag(best.TagName, tagPattern), best.HTMLURL, warn, nil
}

func normalizeTag(tag, pattern string) string {
	if pattern != "" {
		if re, err := regexp.Compile(pattern); err == nil {
			if m := re.FindStringSubmatch(tag); len(m) >= 2 {
				return strings.ReplaceAll(strings.TrimSpace(m[1]), "_", ".")
			}
		}
	}
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(tag), "v"), "V")
}

func (p *RegistryProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	action := model.UpgradeAction{
		ItemID: item.ID,
		Name:   item.Name,
		Source: model.SourceRegistry,
		Mode:   item.UpgradeMode,
		DryRun: dryRun,
	}
	run := resolveRunner(p.RunFunc)
	if item.UpgradeMode == model.UpgradeAuto && item.PackageID != "" {
		pkgSpec := item.PackageID + "@latest"
		action.Command = "npm install -g " + pkgSpec
		if dryRun {
			action.Message = "dry-run: would run " + action.Command
			return action, nil
		}
		runOpts := execx.Options{
			Timeout: 5 * time.Minute,
			Stdin:   os.Stdin,
			Stdout:  os.Stdout,
			Stderr:  os.Stderr,
		}
		if _, err := run(ctx, runOpts, "npm", "install", "-g", pkgSpec); err != nil {
			return action, fmt.Errorf("%s failed: %w", action.Command, err)
		}
		action.Executed = true
		action.Message = "upgraded via npm global"
		return action, nil
	}
	// Manual mode: never run unmanaged installers; surface hint or open release URL.
	if item.UpgradeHint != "" && !strings.HasPrefix(item.UpgradeHint, "http") {
		action.Message = "manual upgrade recommended: " + item.UpgradeHint
		return action, nil
	}
	return openSafeUpgradeURL(ctx, run, action, cmp.Or(item.ReleaseURL, item.UpgradeHint), "opened release URL")
}

func ResolveGitHubToken(ctx context.Context) (string, string) {
	for _, env := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v, env
		}
	}
	if _, ok := execx.LookPath("gh"); !ok {
		return "", ""
	}
	if res, err := execx.Run(ctx, execx.Options{Timeout: 2 * time.Second}, "gh", "auth", "token"); err == nil {
		if tok := strings.TrimSpace(string(res.Stdout)); tok != "" {
			return tok, "gh auth token"
		}
	}
	return "", ""
}

func isNPMManagedBinary(resolvedPath, pkg string) bool {
	owner, _ := globalCLIOwner(resolvedPath, pkg)
	return owner == "npm"
}

// globalCLIOwner names the package manager whose global node_modules holds pkg, with the
// command that upgrades it there. pnpm, bun and yarn use node_modules paths too, but
// `npm install -g` would install a second copy instead of upgrading theirs.
func globalCLIOwner(resolvedPath, pkg string) (owner, upgradeHint string) {
	p := filepath.ToSlash(resolvedPath)
	if pkg == "" || !strings.Contains(p, "/node_modules/"+pkg+"/") {
		return "", ""
	}
	switch lower := strings.ToLower(p); {
	case strings.Contains(lower, "/.pnpm/") || strings.Contains(lower, "/pnpm/"):
		return "pnpm", "pnpm add -g " + pkg + "@latest"
	case strings.Contains(lower, "/.bun/"):
		return "bun", "bun add -g " + pkg + "@latest"
	case strings.Contains(lower, "/yarn/") || strings.Contains(lower, "/.yarn/"):
		return "yarn", "yarn global add " + pkg + "@latest"
	}
	return "npm", ""
}

func extractVersion(output, pattern string) string {
	if pattern != "" {
		if re, err := regexp.Compile(pattern); err == nil {
			if m := re.FindStringSubmatch(output); len(m) >= 2 {
				return strings.TrimSpace(m[1])
			}
		}
	}
	if m := defaultVersionRe.FindStringSubmatch(output); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func dedupStrings(in []string) []string {
	slices.Sort(in)
	return slices.Compact(in)
}
