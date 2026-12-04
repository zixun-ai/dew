package provider

import (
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

	"dew/internal/cache"
	"dew/internal/execx"
	"dew/internal/model"
	"dew/internal/version"
)

//go:embed rules.json
var embeddedRulesJSON []byte

// RegistryRule defines a curated AI/dev CLI check rule.
type RegistryRule struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Binary       string   `json:"binary"`
	VersionArgs  []string `json:"version_args"`
	VersionRegex string   `json:"version_regex"`
	Upstream     string   `json:"upstream"` // "npm" | "github_release"
	Package      string   `json:"package,omitempty"`
	Repo         string   `json:"repo,omitempty"`
	UpgradeHint  string   `json:"upgrade_hint,omitempty"`
}

// RegistryProvider checks curated AI CLIs and popular open-source tools via npm / GitHub Releases.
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
	if err := json.Unmarshal(embeddedRulesJSON, &rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func (p *RegistryProvider) Name() model.Source {
	return model.SourceRegistry
}

func (p *RegistryProvider) Check(ctx context.Context, opts Options) Result {
	start := time.Now()
	res := Result{
		Source:    model.SourceRegistry,
		Available: true,
	}

	lookPath := p.LookPathFunc
	if lookPath == nil {
		lookPath = execx.LookPath
	}

	type detected struct {
		rule    RegistryRule
		binPath string
	}
	var found []detected
	for _, r := range p.Rules {
		if bin, ok := lookPath(r.Binary); ok {
			found = append(found, detected{rule: r, binPath: bin})
		}
	}
	if len(found) == 0 {
		res.Duration = time.Since(start)
		return res
	}

	ghToken, ghTokenSource := ResolveGitHubToken(ctx)

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		items    = make([]model.Item, 0, len(found))
		warnings []string
		sem      = make(chan struct{}, 6)
	)

	for _, d := range found {
		wg.Add(1)
		go func(det detected) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			it, warn := p.checkOne(ctx, det.rule, det.binPath, opts, ghToken, ghTokenSource)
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
	res.Duration = time.Since(start)
	return res
}

func (p *RegistryProvider) checkOne(ctx context.Context, rule RegistryRule, binPath string, opts Options, ghToken, ghTokenSource string) (model.Item, string) {
	resolvedBin := binPath
	if realPath, err := filepath.EvalSymlinks(binPath); err == nil {
		resolvedBin = realPath
	}

	item := model.Item{
		ID:          "registry:" + rule.ID,
		Name:        rule.Name,
		Source:      model.SourceRegistry,
		PackageID:   rule.Package,
		BinaryPath:  resolvedBin,
		UpgradeHint: rule.UpgradeHint,
		UpgradeMode: model.UpgradeManual,
	}
	if item.PackageID == "" {
		item.PackageID = rule.Binary
	}

	// Only mark npm packages as auto-upgradeable when the resolved binary actually
	// lives inside a global node_modules tree for that package.
	if rule.Upstream == "npm" && isNPMManagedBinary(resolvedBin, rule.Package) {
		item.UpgradeMode = model.UpgradeAuto
		item.Note = "npm global"
	}

	runner := p.RunFunc
	if runner == nil {
		runner = execx.Run
	}
	vRes, vErr := runner(ctx, execx.Options{Timeout: 4 * time.Second}, binPath, rule.VersionArgs...)
	combinedOut := strings.TrimSpace(string(vRes.Stdout) + "\n" + string(vRes.Stderr))
	curVer := extractVersion(combinedOut, rule.VersionRegex)
	if vErr != nil && curVer == "" {
		item.Status = model.StatusError
		item.Error = fmt.Sprintf("version probe failed: %v", vErr)
		return item, ""
	}
	if curVer == "" {
		item.Status = model.StatusError
		item.Error = "could not parse version from CLI output"
		return item, ""
	}
	item.CurrentVersion = curVer

	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		latestVer  string
		releaseURL string
		warn       string
		err        error
	)

	switch rule.Upstream {
	case "npm":
		latestVer, releaseURL, err = p.fetchNPMLatest(reqCtx, rule.Package, opts.IncludePrerelease, opts.NoCache)
	case "github_release":
		latestVer, releaseURL, warn, err = p.fetchGitHubLatest(reqCtx, rule.Repo, opts.IncludePrerelease, opts.NoCache, ghToken, ghTokenSource)
	default:
		err = fmt.Errorf("unknown upstream %q", rule.Upstream)
	}

	if err != nil {
		item.Status = model.StatusError
		item.Error = err.Error()
		return item, warn
	}

	item.LatestVersion = latestVer
	item.ReleaseURL = releaseURL
	if version.Compare(curVer, latestVer) < 0 {
		item.Status = model.StatusOutdated
	} else {
		item.Status = model.StatusUpToDate
	}
	return item, warn
}

func (p *RegistryProvider) fetchNPMLatest(ctx context.Context, pkg string, includePre, noCache bool) (string, string, error) {
	base := strings.TrimRight(p.NPMBaseURL, "/")
	if base == "" {
		base = "https://registry.npmjs.org"
	}
	// Use the tiny dist-tags endpoint (~100 bytes instead of multi-MiB full packument).
	endpoint := base + "/-/package/" + url.PathEscape(pkg) + "/dist-tags"

	res, err := p.Client.Get(ctx, endpoint, map[string]string{
		"Accept": "application/json",
	}, noCache)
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

func (p *RegistryProvider) fetchGitHubLatest(ctx context.Context, repo string, includePre, noCache bool, token, tokenSource string) (string, string, string, error) {
	base := strings.TrimRight(p.GitHubAPIURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", base, repo)
	if includePre {
		endpoint = fmt.Sprintf("%s/repos/%s/releases?per_page=10", base, repo)
	}

	headers := map[string]string{
		"Accept": "application/vnd.github+json",
	}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}

	res, err := p.Client.Get(ctx, endpoint, headers, noCache)
	warn := ""
	if err != nil && res.StatusCode == http.StatusUnauthorized && token != "" {
		// Retry anonymously when a stale local gh token fails authentication.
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

	if !includePre {
		var rel ghRelease
		if err := json.Unmarshal(res.Body, &rel); err != nil {
			return "", "", warn, fmt.Errorf("decode github release: %w", err)
		}
		return strings.TrimPrefix(strings.TrimPrefix(rel.TagName, "v"), "V"), rel.HTMLURL, warn, nil
	}

	var rels []ghRelease
	if err := json.Unmarshal(res.Body, &rels); err != nil {
		return "", "", warn, fmt.Errorf("decode github releases: %w", err)
	}
	var best ghRelease
	for _, r := range rels {
		if r.Draft || r.TagName == "" {
			continue
		}
		if best.TagName == "" || version.Compare(best.TagName, r.TagName) < 0 {
			best = r
		}
	}
	if best.TagName == "" {
		return "", "", warn, fmt.Errorf("no releases found for %s", repo)
	}
	return strings.TrimPrefix(strings.TrimPrefix(best.TagName, "v"), "V"), best.HTMLURL, warn, nil
}

func (p *RegistryProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	action := model.UpgradeAction{
		ItemID: item.ID,
		Name:   item.Name,
		Source: model.SourceRegistry,
		Mode:   item.UpgradeMode,
		DryRun: dryRun,
	}

	runner := p.RunFunc
	if runner == nil {
		runner = execx.Run
	}

	if item.UpgradeMode == model.UpgradeAuto && item.PackageID != "" {
		pkgSpec := item.PackageID + "@latest"
		cmdStr := "npm install -g " + pkgSpec
		action.Command = cmdStr
		if dryRun {
			action.Message = "dry-run: would run " + cmdStr
			return action, nil
		}
		_, err := runner(ctx, execx.Options{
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
	targetURL := item.ReleaseURL
	if targetURL == "" {
		targetURL = item.UpgradeHint
	}
	action.Opened = targetURL
	if dryRun {
		action.Message = "manual safe mode: would open " + targetURL
		return action, nil
	}
	if targetURL != "" {
		if !isSafeHTTPURL(targetURL) {
			return action, fmt.Errorf("refusing to open non-http(s) URL: %q", targetURL)
		}
		if _, err := runner(ctx, execx.Options{Timeout: 5 * time.Second}, "open", targetURL); err != nil {
			return action, fmt.Errorf("open %s: %w", targetURL, err)
		}
		action.Executed = true
		action.Message = "opened release URL"
	}
	return action, nil
}

// ResolveGitHubToken checks GITHUB_TOKEN, GH_TOKEN, then `gh auth token`.
func ResolveGitHubToken(ctx context.Context) (token, source string) {
	if v := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); v != "" {
		return v, "GITHUB_TOKEN"
	}
	if v := strings.TrimSpace(os.Getenv("GH_TOKEN")); v != "" {
		return v, "GH_TOKEN"
	}
	if _, ok := execx.LookPath("gh"); !ok {
		return "", ""
	}
	res, err := execx.Run(ctx, execx.Options{Timeout: 2 * time.Second}, "gh", "auth", "token")
	if err != nil {
		return "", ""
	}
	tok := strings.TrimSpace(string(res.Stdout))
	if tok == "" {
		return "", ""
	}
	return tok, "gh auth token"
}

func isNPMManagedBinary(resolvedPath, pkg string) bool {
	if pkg == "" || resolvedPath == "" {
		return false
	}
	slashed := filepath.ToSlash(resolvedPath)
	return strings.Contains(slashed, "/node_modules/"+pkg+"/")
}

func extractVersion(output, pattern string) string {
	if pattern != "" {
		if re, err := regexp.Compile(pattern); err == nil {
			if m := re.FindStringSubmatch(output); len(m) >= 2 {
				return strings.TrimSpace(m[1])
			}
		}
	}
	re := regexp.MustCompile(`v?(\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?)`)
	if m := re.FindStringSubmatch(output); len(m) >= 2 {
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
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
