package provider

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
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

const sparkleConcurrency = 8

var sparkleTitlePreRe = regexp.MustCompile(`(?i)\b(alpha|beta|nightly|canary|rc\d*)\b`)

// SparkleProvider checks macOS .app bundles that publish a Sparkle SUFeedURL.
type SparkleProvider struct {
	Client  *cache.Client
	Timeout time.Duration
	RunFunc func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewSparkleProvider(c *cache.Client) *SparkleProvider {
	if c == nil {
		c = cache.New("", 8*time.Second)
	}
	return &SparkleProvider{
		Client:  c,
		Timeout: 8 * time.Second,
		RunFunc: execx.Run,
	}
}

func (p *SparkleProvider) Name() model.Source {
	return model.SourceSparkle
}

func (p *SparkleProvider) Check(ctx context.Context, opts Options) Result {
	start := time.Now()
	res := Result{
		Source:    model.SourceSparkle,
		Available: true,
	}

	var targets []appscan.AppBundle
	for _, app := range opts.Apps {
		if app.SUFeedURL == "" || app.HasMASReceipt {
			continue
		}
		targets = append(targets, app)
	}
	if len(targets) == 0 {
		res.Duration = time.Since(start)
		return res
	}

	sem := make(chan struct{}, sparkleConcurrency)
	items := make([]model.Item, len(targets))
	var wg sync.WaitGroup

	for i, app := range targets {
		wg.Add(1)
		go func(idx int, a appscan.AppBundle) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			items[idx] = p.checkOne(ctx, a, opts)
		}(i, app)
	}
	wg.Wait()

	res.Items = items
	res.Duration = time.Since(start)
	return res
}

func (p *SparkleProvider) checkOne(ctx context.Context, app appscan.AppBundle, opts Options) model.Item {
	idKey := app.BundleID
	if idKey == "" {
		idKey = strings.ToLower(strings.ReplaceAll(app.Name, " ", "-"))
	}
	base := model.Item{
		ID:             "sparkle:" + idKey,
		Name:           app.Name,
		Source:         model.SourceSparkle,
		BundleID:       app.BundleID,
		AppPath:        app.Path,
		CurrentVersion: app.ShortVersion,
		CurrentBuild:   app.BuildVersion,
		UpgradeMode:    model.UpgradeManual,
	}

	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	fetchRes, err := p.Client.Get(reqCtx, app.SUFeedURL, map[string]string{
		"Accept": "application/rss+xml, application/xml, text/xml;q=0.9, */*;q=0.5",
	}, opts.NoCache)
	if err != nil {
		base.Status = model.StatusError
		base.Error = fmt.Sprintf("fetch appcast: %v", err)
		return base
	}

	entries, err := ParseAppcast(fetchRes.Body)
	if err != nil {
		base.Status = model.StatusError
		base.Error = fmt.Sprintf("parse appcast: %v", err)
		return base
	}

	best, ok := SelectBestSparkleEntry(entries, opts.MacOSVersion, opts.Arch, opts.IncludePrerelease)
	if !ok {
		base.LatestVersion = base.CurrentVersion
		base.LatestBuild = base.CurrentBuild
		base.Status = model.StatusUpToDate
		base.Note = "no compatible release"
		return base
	}

	latestShort, embeddedBuild := version.SplitComposite(best.ShortVersion)
	latestBuild := best.Version
	if latestBuild == "" {
		latestBuild = embeddedBuild
	}
	base.LatestVersion = latestShort
	if base.LatestVersion == "" {
		base.LatestVersion = latestBuild
	}
	base.LatestBuild = latestBuild
	base.DownloadURL = best.EnclosureURL
	base.ReleaseURL = best.ReleaseNotesLink
	if base.ReleaseURL == "" {
		base.ReleaseURL = best.Link
	}

	cmp := version.CompareSparkle(app.ShortVersion, app.BuildVersion, latestShort, latestBuild)
	if cmp < 0 {
		base.Status = model.StatusOutdated
		if best.Channel != "" {
			base.Note = "channel:" + best.Channel
		} else if best.EdSignature != "" {
			base.Note = "edDSA signed"
		}
	} else {
		base.Status = model.StatusUpToDate
	}

	return base
}

// Upgrade for Sparkle apps in v0.1 strictly avoids modifying /Applications/*.app;
// it only prints verification metadata or opens the official download/release URL.
func (p *SparkleProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	targetURL := item.DownloadURL
	if targetURL == "" {
		targetURL = item.ReleaseURL
	}
	action := model.UpgradeAction{
		ItemID: item.ID,
		Name:   item.Name,
		Source: model.SourceSparkle,
		Mode:   model.UpgradeManual,
		Opened: targetURL,
		DryRun: dryRun,
	}
	if targetURL == "" {
		action.Message = "no download or release URL available; update inside the app"
		return action, nil
	}
	if !isSafeHTTPURL(targetURL) {
		return action, fmt.Errorf("refusing to open non-http(s) URL: %q", targetURL)
	}
	if dryRun {
		action.Message = "manual safe mode (v0.1): would open " + targetURL
		return action, nil
	}

	runner := p.RunFunc
	if runner == nil {
		runner = execx.Run
	}
	if _, err := runner(ctx, execx.Options{Timeout: 5 * time.Second}, "open", targetURL); err != nil {
		return action, fmt.Errorf("open %s: %w", targetURL, err)
	}
	action.Executed = true
	action.Message = "opened official download/release URL (v0.1 never overwrites /Applications/*.app)"
	return action, nil
}

// SparkleEntry holds normalized metadata from one <item> in a Sparkle Appcast feed.
type SparkleEntry struct {
	Title                string
	Version              string // sparkle:version (build number)
	ShortVersion         string // sparkle:shortVersionString
	MinimumSystemVersion string
	MaximumSystemVersion string
	Channel              string
	HardwareRequirements string
	ReleaseNotesLink     string
	Link                 string
	EnclosureURL         string
	EnclosureOS          string
	EdSignature          string
}

// ParseAppcast parses Sparkle 1 (enclosure attributes) and Sparkle 2 (item child elements) RSS XML.
func ParseAppcast(data []byte) ([]SparkleEntry, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false

	var entries []SparkleEntry
	var cur *SparkleEntry
	inItem := false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if local == "item" {
				inItem = true
				cur = &SparkleEntry{}
				continue
			}
			if !inItem || cur == nil {
				continue
			}
			switch local {
			case "deltas":
				_ = dec.Skip()
			case "title":
				cur.Title = readElementText(dec)
			case "link":
				cur.Link = readElementText(dec)
			case "version":
				if v := readElementText(dec); v != "" {
					cur.Version = v
				}
			case "shortversionstring":
				if v := readElementText(dec); v != "" {
					cur.ShortVersion = v
				}
			case "minimumsystemversion":
				cur.MinimumSystemVersion = readElementText(dec)
			case "maximumsystemversion":
				cur.MaximumSystemVersion = readElementText(dec)
			case "channel":
				cur.Channel = strings.TrimSpace(readElementText(dec))
			case "hardwarerequirements":
				cur.HardwareRequirements = strings.TrimSpace(readElementText(dec))
			case "releasenoteslink":
				cur.ReleaseNotesLink = strings.TrimSpace(readElementText(dec))
			case "enclosure":
				if cur.EnclosureURL != "" {
					_ = dec.Skip()
					continue
				}
				for _, attr := range t.Attr {
					switch strings.ToLower(attr.Name.Local) {
					case "url":
						cur.EnclosureURL = strings.TrimSpace(attr.Value)
					case "version":
						if cur.Version == "" {
							cur.Version = strings.TrimSpace(attr.Value)
						}
					case "shortversionstring":
						if cur.ShortVersion == "" {
							cur.ShortVersion = strings.TrimSpace(attr.Value)
						}
					case "os":
						cur.EnclosureOS = strings.TrimSpace(attr.Value)
					case "edsignature":
						cur.EdSignature = strings.TrimSpace(attr.Value)
					}
				}
			}
		case xml.EndElement:
			if strings.ToLower(t.Name.Local) == "item" && inItem && cur != nil {
				if cur.Version != "" || cur.ShortVersion != "" {
					entries = append(entries, *cur)
				}
				cur = nil
				inItem = false
			}
		}
	}

	return entries, nil
}

func readElementText(dec *xml.Decoder) string {
	var sb strings.Builder
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 1 {
				sb.Write(t)
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

// SelectBestSparkleEntry filters entries by OS, macOS min/max version, CPU arch,
// and prerelease preference, returning the highest compatible release.
func SelectBestSparkleEntry(entries []SparkleEntry, macOSVer, arch string, includePrerelease bool) (SparkleEntry, bool) {
	var best SparkleEntry
	found := false

	for _, e := range entries {
		if !isMacOSEntry(e.EnclosureOS) {
			continue
		}
		if !version.MeetsMinOS(macOSVer, e.MinimumSystemVersion) {
			continue
		}
		if e.MaximumSystemVersion != "" && macOSVer != "" && version.Compare(macOSVer, e.MaximumSystemVersion) > 0 {
			continue
		}
		if !matchesArch(e, arch) {
			continue
		}
		if !includePrerelease && isSparklePrerelease(e) {
			continue
		}
		if !found {
			best = e
			found = true
			continue
		}
		if version.CompareSparkle(best.ShortVersion, best.Version, e.ShortVersion, e.Version) < 0 {
			best = e
		}
	}

	return best, found
}

func isMacOSEntry(osAttr string) bool {
	if osAttr == "" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(osAttr))
	return low == "macos" || low == "osx" || low == "darwin"
}

func isSparklePrerelease(e SparkleEntry) bool {
	if ch := strings.ToLower(strings.TrimSpace(e.Channel)); ch != "" && ch != "release" && ch != "stable" && ch != "default" {
		return true
	}
	if version.IsPrerelease(e.ShortVersion) || version.IsPrerelease(e.Version) {
		return true
	}
	return sparkleTitlePreRe.MatchString(e.Title)
}

func isSafeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func matchesArch(e SparkleEntry, arch string) bool {
	if arch == "" {
		return true
	}
	// Check hardwareRequirements first (Sparkle 2 standard values: "arm64", "x86_64").
	hw := strings.ToLower(strings.TrimSpace(e.HardwareRequirements))
	if hw != "" {
		switch arch {
		case "arm64":
			if strings.Contains(hw, "x86") && !strings.Contains(hw, "arm64") {
				return false
			}
		case "amd64":
			if strings.Contains(hw, "arm64") && !strings.Contains(hw, "x86") {
				return false
			}
		}
	}

	// Inspect enclosure filename/URL for explicit single-arch markers.
	lowURL := strings.ToLower(e.EnclosureURL)
	if lowURL == "" || strings.Contains(lowURL, "universal") {
		return true
	}
	hasArm := strings.Contains(lowURL, "arm64") || strings.Contains(lowURL, "aarch64") || strings.Contains(lowURL, "apple-silicon") || strings.Contains(lowURL, "applesilicon")
	hasX86 := strings.Contains(lowURL, "x86_64") || strings.Contains(lowURL, "x64") || strings.Contains(lowURL, "amd64") || strings.Contains(lowURL, "intel")

	if hasArm && hasX86 {
		return true
	}
	if arch == "arm64" && hasX86 && !hasArm {
		return false
	}
	if arch == "amd64" && hasArm && !hasX86 {
		return false
	}
	return true
}
