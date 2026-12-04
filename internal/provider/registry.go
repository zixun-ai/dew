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

type RegistryRule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Binary       string   `json:"binary,omitempty"`
	BundleID     string   `json:"bundle_id,omitempty"`
	VersionField string   `json:"version_field,omitempty"` // "short" (default) | "build"
	VersionArgs  []string `json:"version_args,omitempty"`
	VersionRegex string   `json:"version_regex,omitempty"`
	Upstream     string   `json:"upstream"` // "npm" | "github_release" | "brew_cask"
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
	LookPathFunc func(string) (string, bool)
	RunFunc      func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewRegistryProvider(c *cache.Client) *RegistryProvider {
	if c == nil {
		c = cache.New("", 8*time.Second)
	}
	rules, _ := LoadEmbeddedRules()
	return &RegistryProvider{
		Client:       c,
		Rules:        rules,
		Timeout:      8 * time.Second,
		NPMBaseURL:   "https://registry.npmjs.org",
		GitHubAPIURL: "https://api.github.com",
		LookPathFunc: execx.LookPath,
		RunFunc:      execx.Run,
	}
}

func LoadEmbeddedRules() ([]RegistryRule, error) {
	var rules []RegistryRule
	return rules, json.Unmarshal(embeddedRulesJSON, &rules)
}

func RegistryBundleIDs() map[string]bool {
	rules, err := LoadEmbeddedRules()
	if err != nil {
		return nil
	}
	m := make(map[string]bool)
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

	type detectedCLI struct {
		rule    RegistryRule
		binPath string
	}
	type detectedApp struct {
		rule RegistryRule
		app  appscan.AppBundle
	}
	var (
		foundCLIs  []detectedCLI
		foundApps  []detectedApp
		caskTokens []string
		needGH     bool
	)
	for _, r := range p.Rules {
		if r.Binary != "" {
			if bin, ok := lookPath(r.Binary); ok {
				foundCLIs = append(foundCLIs, detectedCLI{rule: r, binPath: bin})
				needGH = needGH || r.Upstream == "github_release"
			}
			continue
		}
		if r.BundleID != "" {
			if app, ok := appByBundle[strings.ToLower(r.BundleID)]; ok {
				foundApps = append(foundApps, detectedApp{rule: r, app: app})
				needGH = needGH || r.Upstream == "github_release"
				if r.Upstream == "brew_cask" && r.Package != "" {
					caskTokens = append(caskTokens, r.Package)
				}
			}
		}
	}
	if len(foundCLIs) == 0 && len(foundApps) == 0 {
		return res
	}

	var ghToken, ghTokenSource string
	if needGH {
		ghToken, ghTokenSource = ResolveGitHubToken(ctx)
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		items    = make([]model.Item, 0, len(foundCLIs)+len(foundApps))
		warnings []string
		sem      = make(chan struct{}, 6)
	)

	// Run the batched local brew cask catalog lookup concurrently with npm/GitHub HTTP checks.
	if len(caskTokens) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			caskInfo, caskErr := p.fetchBrewCaskCatalog(ctx, caskTokens)
			mu.Lock()
			defer mu.Unlock()
			if caskErr != nil {
				warnings = append(warnings, fmt.Sprintf("brew cask catalog: %v", caskErr))
				return
			}
			for _, d := range foundApps {
				if d.rule.Upstream != "brew_cask" {
					continue
				}
				if it, ok := buildBrewCatalogAppItem(d.rule, d.app, caskInfo); ok {
					items = append(items, it)
				}
			}
		}()
	}

	for _, d := range foundCLIs {
		wg.Add(1)
		go func(det detectedCLI) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			it, warn := p.checkOneCLI(ctx, det.rule, det.binPath, opts, ghToken, ghTokenSource)
			mu.Lock()
			items = append(items, it)
			if warn != "" {
				warnings = append(warnings, warn)
			}
			mu.Unlock()
		}(d)
	}
	for _, d := range foundApps {
		if d.rule.Upstream == "brew_cask" {
			continue
		}
		wg.Add(1)
		go func(det detectedApp) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			it, warn := p.checkOneApp(ctx, det.rule, det.app, opts, ghToken, ghTokenSource)
			mu.Lock()
			items = append(items, it)
			if warn != "" {
				warnings = append(warnings, warn)
			}
			mu.Unlock()
		}(d)
	}
	wg.Wait()

	res.Items = items
	res.Warnings = dedupStrings(warnings)
	return res
}

type brewCatalogCask struct {
	Token    string `json:"token"`
	Version  string `json:"version"`
	Homepage string `json:"homepage"`
}

func (p *RegistryProvider) fetchBrewCaskCatalog(ctx context.Context, tokens []string) (map[string]brewCatalogCask, error) {
	if _, ok := resolveLookPath(p.LookPathFunc)("brew"); !ok {
		return nil, fmt.Errorf("brew CLI not found")
	}
	args := append([]string{"info", "--json=v2", "--cask"}, tokens...)
	out, err := resolveRunner(p.RunFunc)(ctx, execx.Options{
		Env:     brewEnv,
		Timeout: resolveTimeout(p.Timeout, 15*time.Second),
	}, "brew", args...)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Casks []brewCatalogCask `json:"casks"`
	}
	if err := json.Unmarshal(out.Stdout, &payload); err != nil {
		return nil, err
	}
	m := make(map[string]brewCatalogCask, len(payload.Casks))
	for _, c := range payload.Casks {
		m[c.Token] = c
	}
	return m, nil
}

func buildBrewCatalogAppItem(rule RegistryRule, app appscan.AppBundle, catalog map[string]brewCatalogCask) (model.Item, bool) {
	c, ok := catalog[rule.Package]
	if !ok || c.Version == "" || strings.EqualFold(c.Version, "latest") {
		return model.Item{}, false
	}
	curVer := appVersionForRule(app, rule)
	if curVer == "" {
		return model.Item{}, false
	}
	// Homebrew Cask versions often append ",<build/hash>" metadata; strip for display and comparison.
	latestVer, _, _ := strings.Cut(c.Version, ",")
	latestVer = strings.TrimSpace(latestVer)
	status := model.StatusUpToDate
	if version.Parse(curVer).Valid && version.Parse(latestVer).Valid && version.Compare(curVer, latestVer) < 0 {
		status = model.StatusOutdated
	}
	return model.Item{
		ID:             "registry:" + rule.ID,
		Name:           cmp.Or(rule.Name, app.Name),
		Source:         model.SourceRegistry,
		PackageID:      rule.Package,
		BundleID:       app.BundleID,
		AppPath:        app.Path,
		CurrentVersion: curVer,
		LatestVersion:  latestVer,
		CurrentBuild:   app.BuildVersion,
		Status:         status,
		UpgradeMode:    model.UpgradeManual,
		ReleaseURL:     c.Homepage,
		UpgradeHint:    cmp.Or(rule.UpgradeHint, c.Homepage),
		Note:           "brew cask catalog",
	}, true
}

func appVersionForRule(app appscan.AppBundle, rule RegistryRule) string {
	if rule.VersionField == "build" {
		return cmp.Or(app.BuildVersion, app.ShortVersion)
	}
	return cmp.Or(app.ShortVersion, app.BuildVersion)
}

func (p *RegistryProvider) checkOneApp(ctx context.Context, rule RegistryRule, app appscan.AppBundle, opts Options, ghToken, ghTokenSource string) (model.Item, string) {
	curVer := appVersionForRule(app, rule)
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
		item.Status, item.Error = model.StatusError, "missing app version in Info.plist"
		return item, ""
	}
	reqCtx, cancel := context.WithTimeout(ctx, resolveTimeout(p.Timeout, 8*time.Second))
	defer cancel()

	latestVer, releaseURL, warn, err := p.fetchGitHubLatest(reqCtx, rule.Repo, rule.VersionRegex, opts.IncludePrerelease, opts.NoCache, ghToken, ghTokenSource)
	if err != nil {
		item.Status, item.Error = model.StatusError, err.Error()
		return item, warn
	}
	item.LatestVersion, item.ReleaseURL = latestVer, releaseURL
	if version.Compare(curVer, latestVer) < 0 {
		item.Status = model.StatusOutdated
	} else {
		item.Status = model.StatusUpToDate
	}
	return item, warn
}

func (p *RegistryProvider) checkOneCLI(ctx context.Context, rule RegistryRule, binPath string, opts Options, ghToken, ghTokenSource string) (model.Item, string) {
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

	// Only auto-upgrade npm CLIs whose resolved binary lives inside global node_modules for that package.
	if rule.Upstream == "npm" && isNPMManagedBinary(resolvedBin, rule.Package) {
		item.UpgradeMode = model.UpgradeAuto
		item.Note = "npm global"
	}

	vRes, vErr := resolveRunner(p.RunFunc)(ctx, execx.Options{Timeout: 4 * time.Second}, binPath, rule.VersionArgs...)
	curVer := extractVersion(strings.TrimSpace(string(vRes.Stdout)+"\n"+string(vRes.Stderr)), rule.VersionRegex)
	if curVer == "" {
		item.Status = model.StatusError
		if vErr != nil {
			item.Error = fmt.Sprintf("version probe failed: %v", vErr)
		} else {
			item.Error = "could not parse version from CLI output"
		}
		return item, ""
	}
	item.CurrentVersion = curVer

	reqCtx, cancel := context.WithTimeout(ctx, resolveTimeout(p.Timeout, 8*time.Second))
	defer cancel()

	var latestVer, releaseURL, warn string
	var err error
	switch rule.Upstream {
	case "npm":
		latestVer, releaseURL, err = p.fetchNPMLatest(reqCtx, rule.Package, opts.IncludePrerelease, opts.NoCache)
	case "github_release":
		latestVer, releaseURL, warn, err = p.fetchGitHubLatest(reqCtx, rule.Repo, "", opts.IncludePrerelease, opts.NoCache, ghToken, ghTokenSource)
	default:
		err = fmt.Errorf("unknown upstream %q", rule.Upstream)
	}
	if err != nil {
		item.Status, item.Error = model.StatusError, err.Error()
		return item, warn
	}

	item.LatestVersion, item.ReleaseURL = latestVer, releaseURL
	if version.Compare(curVer, latestVer) < 0 {
		item.Status = model.StatusOutdated
	} else {
		item.Status = model.StatusUpToDate
	}
	return item, warn
}

func (p *RegistryProvider) fetchNPMLatest(ctx context.Context, pkg string, includePre, noCache bool) (string, string, error) {
	base := strings.TrimRight(cmp.Or(p.NPMBaseURL, "https://registry.npmjs.org"), "/")
	// Use the tiny dist-tags endpoint (~100B instead of multi-MiB packument).
	endpoint := base + "/-/package/" + url.PathEscape(pkg) + "/dist-tags"

	res, err := p.Client.Get(ctx, endpoint, map[string]string{"Accept": "application/json"}, noCache)
	if err != nil {
		return "", "", fmt.Errorf("npm registry: %w", err)
	}

	var distTags map[string]string
	if err := json.Unmarshal(res.Body, &distTags); err != nil {
		return "", "", fmt.Errorf("decode npm dist-tags: %w", err)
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
		return "", "", fmt.Errorf("npm package %s has no latest dist-tag", pkg)
	}
	return best, "https://www.npmjs.com/package/" + pkg, nil
}

func (p *RegistryProvider) fetchGitHubLatest(ctx context.Context, repo, tagPattern string, includePre, noCache bool, token, tokenSource string) (string, string, string, error) {
	base := strings.TrimRight(cmp.Or(p.GitHubAPIURL, "https://api.github.com"), "/")
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", base, repo)
	if includePre {
		endpoint = fmt.Sprintf("%s/repos/%s/releases?per_page=10", base, repo)
	}

	headers := map[string]string{"Accept": "application/vnd.github+json"}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}

	res, err := p.Client.Get(ctx, endpoint, headers, noCache)
	warn := ""
	if err != nil && res.StatusCode == http.StatusUnauthorized && token != "" {
		// Retry anonymously when a stale local gh token fails auth.
		delete(headers, "Authorization")
		warn = fmt.Sprintf("GitHub token from %s rejected (401); retried anonymously", tokenSource)
		res, err = p.Client.Get(ctx, endpoint, headers, noCache)
	}
	if err != nil {
		if res.StatusCode == http.StatusForbidden && res.Header.Get("X-RateLimit-Remaining") == "0" {
			return "", "", warn, fmt.Errorf("GitHub API rate limit exceeded (set GITHUB_TOKEN or run 'gh auth login')")
		}
		return "", "", warn, fmt.Errorf("github releases: %w", err)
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
			if !r.Draft && r.TagName != "" && (best.TagName == "" || version.Compare(normalizeTag(best.TagName, tagPattern), normalizeTag(r.TagName, tagPattern)) < 0) {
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
		ItemID: item.ID, Name: item.Name, Source: model.SourceRegistry, Mode: item.UpgradeMode, DryRun: dryRun,
	}
	run := resolveRunner(p.RunFunc)

	if item.UpgradeMode == model.UpgradeAuto && item.PackageID != "" {
		pkgSpec := item.PackageID + "@latest"
		cmdStr := "npm install -g " + pkgSpec
		action.Command = cmdStr
		if dryRun {
			action.Message = "dry-run: would run " + cmdStr
			return action, nil
		}
		_, err := run(ctx, execx.Options{
			Timeout: 5 * time.Minute,
			Stdout:  os.Stdout,
			Stderr:  os.Stderr,
		}, "npm", "install", "-g", pkgSpec)
		if err != nil {
			return action, fmt.Errorf("%s failed: %w", cmdStr, err)
		}
		action.Executed = true
		action.Message = "upgraded via npm global"
		return action, nil
	}

	// Manual mode: never run arbitrary unmanaged installers; surface hint or open release URL.
	if item.UpgradeHint != "" && !strings.HasPrefix(item.UpgradeHint, "http") {
		action.Message = "manual upgrade recommended: " + item.UpgradeHint
		return action, nil
	}
	targetURL := cmp.Or(item.ReleaseURL, item.UpgradeHint)
	action.Opened = targetURL
	if dryRun {
		action.Message = "manual safe mode: would open " + targetURL
		return action, nil
	}
	if targetURL != "" {
		if !isSafeHTTPURL(targetURL) {
			return action, fmt.Errorf("refusing to open non-http(s) URL: %q", targetURL)
		}
		if _, err := run(ctx, execx.Options{Timeout: 5 * time.Second}, "open", targetURL); err != nil {
			return action, fmt.Errorf("open %s: %w", targetURL, err)
		}
		action.Executed = true
		action.Message = "opened release URL"
	}
	return action, nil
}

func ResolveGitHubToken(ctx context.Context) (token, source string) {
	for _, env := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v, env
		}
	}
	if _, ok := execx.LookPath("gh"); !ok {
		return "", ""
	}
	res, err := execx.Run(ctx, execx.Options{Timeout: 2 * time.Second}, "gh", "auth", "token")
	if err != nil {
		return "", ""
	}
	if tok := strings.TrimSpace(string(res.Stdout)); tok != "" {
		return tok, "gh auth token"
	}
	return "", ""
}

func isNPMManagedBinary(resolvedPath, pkg string) bool {
	return pkg != "" && resolvedPath != "" && strings.Contains(filepath.ToSlash(resolvedPath), "/node_modules/"+pkg+"/")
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
	if len(in) <= 1 {
		return in
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
