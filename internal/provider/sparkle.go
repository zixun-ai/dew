package provider

import (
	"bytes"
	"cmp"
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

type SparkleProvider struct {
	Client  *cache.Client
	Timeout time.Duration
	RunFunc func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewSparkleProvider(c *cache.Client) *SparkleProvider {
	if c == nil {
		c = cache.New("", 8*time.Second)
	}
	return &SparkleProvider{Client: c, Timeout: feedTimeout, RunFunc: execx.Run}
}

func (p *SparkleProvider) Name() model.Source { return model.SourceSparkle }

func (p *SparkleProvider) Check(ctx context.Context, opts Options) (res Result) {
	start := time.Now()
	res = Result{Source: model.SourceSparkle, Available: true}
	defer func() { res.Duration = time.Since(start) }()

	var targets []appscan.AppBundle
	for _, app := range opts.Apps {
		if app.SUFeedURL != "" && !app.HasMASReceipt {
			targets = append(targets, app)
		}
	}
	if len(targets) == 0 {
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
	return res
}

func (p *SparkleProvider) checkOne(ctx context.Context, app appscan.AppBundle, opts Options) model.Item {
	idKey := cmp.Or(app.BundleID, strings.ToLower(strings.ReplaceAll(app.Name, " ", "-")))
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

	reqCtx, cancel := context.WithTimeout(ctx, resolveTimeout(p.Timeout, feedTimeout))
	defer cancel()

	fetchRes, err := p.Client.Get(reqCtx, app.SUFeedURL, map[string]string{
		"Accept": "application/rss+xml, application/xml, text/xml;q=0.9, */*;q=0.5",
	}, opts.NoCache)
	if err != nil {
		base.Status, base.Error = model.StatusError, fmt.Sprintf("fetch appcast: %v", err)
		return base
	}

	item := evaluateAppcast(base, app, fetchRes.Body, opts)
	if fetchRes.Stale {
		item.Note = joinNote(item.Note, staleNote(fetchRes.FetchedAt))
	}
	return item
}

func evaluateAppcast(base model.Item, app appscan.AppBundle, feed []byte, opts Options) model.Item {
	entries, err := ParseAppcast(feed)
	if err != nil {
		base.Status, base.Error = model.StatusError, fmt.Sprintf("parse appcast: %v", err)
		return base
	}

	best, ok := SelectBestSparkleEntry(entries, opts.MacOSVersion, opts.Arch, opts.IncludePrerelease)
	if !ok {
		base.LatestVersion, base.LatestBuild = base.CurrentVersion, base.CurrentBuild
		base.Status, base.Note = model.StatusUpToDate, "no compatible release"
		return base
	}

	latestShort, embeddedBuild := version.SplitComposite(best.ShortVersion)
	latestBuild := cmp.Or(best.Version, embeddedBuild)
	base.LatestVersion = cmp.Or(latestShort, latestBuild)
	base.LatestBuild = latestBuild
	base.DownloadURL = best.EnclosureURL
	base.ReleaseURL = cmp.Or(best.ReleaseNotesLink, best.Link)

	if version.CompareSparkle(app.ShortVersion, app.BuildVersion, latestShort, latestBuild) < 0 {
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

// feedTimeout is the whole budget for one upstream lookup (Sparkle feed, npm, GitHub):
// long enough for slow feeds behind a proxy, with room for one retry after a fast failure.
const feedTimeout = 12 * time.Second

func staleNote(fetchedAt time.Time) string {
	return "server unreachable or too slow; using data cached " + fetchedAt.Local().Format("2006-01-02 15:04")
}

// v0.1 never modifies /Applications/*.app; Upgrade only opens the official download/release URL.
func (p *SparkleProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	targetURL := cmp.Or(item.DownloadURL, item.ReleaseURL)
	action := model.UpgradeAction{
		ItemID: item.ID,
		Name:   item.Name,
		Source: model.SourceSparkle,
		Mode:   model.UpgradeManual,
		DryRun: dryRun,
	}
	if targetURL == "" {
		action.Message = "no download or release URL available; update inside the app"
		return action, nil
	}
	return openSafeUpgradeURL(
		ctx,
		resolveRunner(p.RunFunc),
		action,
		targetURL,
		"opened official download/release URL (v0.1 never overwrites /Applications/*.app)",
	)
}

func openSafeUpgradeURL(
	ctx context.Context,
	run CommandRunner,
	action model.UpgradeAction,
	targetURL, okMsg string,
) (model.UpgradeAction, error) {
	action.Opened = targetURL
	if targetURL == "" {
		return action, nil
	}
	if !isSafeHTTPURL(targetURL) {
		return action, fmt.Errorf("refusing to open non-http(s) URL: %q", targetURL)
	}
	if action.DryRun {
		action.Message = "manual safe mode: would open " + targetURL
		return action, nil
	}
	if _, err := run(ctx, execx.Options{Timeout: 5 * time.Second}, "open", targetURL); err != nil {
		return action, fmt.Errorf("open %s: %w", targetURL, err)
	}
	action.Executed = true
	action.Message = okMsg
	return action, nil
}

type SparkleEntry struct {
	Title                string
	Version              string // sparkle:version (build)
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

// ParseAppcast supports both Sparkle 1 (enclosure attributes) and Sparkle 2 (item child elements).
func ParseAppcast(data []byte) ([]SparkleEntry, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false

	var entries []SparkleEntry
	var cur *SparkleEntry

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			if local == "item" {
				cur = &SparkleEntry{}
				continue
			}
			if cur == nil {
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
				cur.Version = cmp.Or(readElementText(dec), cur.Version)
			case "shortversionstring":
				cur.ShortVersion = cmp.Or(readElementText(dec), cur.ShortVersion)
			case "minimumsystemversion":
				cur.MinimumSystemVersion = readElementText(dec)
			case "maximumsystemversion":
				cur.MaximumSystemVersion = readElementText(dec)
			case "channel":
				cur.Channel = readElementText(dec)
			case "hardwarerequirements":
				cur.HardwareRequirements = readElementText(dec)
			case "releasenoteslink":
				cur.ReleaseNotesLink = readElementText(dec)
			case "enclosure":
				if cur.EnclosureURL != "" {
					_ = dec.Skip()
					continue
				}
				for _, attr := range t.Attr {
					val := strings.TrimSpace(attr.Value)
					switch strings.ToLower(attr.Name.Local) {
					case "url":
						cur.EnclosureURL = val
					case "version":
						cur.Version = cmp.Or(cur.Version, val)
					case "shortversionstring":
						cur.ShortVersion = cmp.Or(cur.ShortVersion, val)
					case "os":
						cur.EnclosureOS = val
					case "edsignature":
						cur.EdSignature = val
					}
				}
			}
		case xml.EndElement:
			if strings.ToLower(t.Name.Local) == "item" && cur != nil {
				if cur.Version != "" || cur.ShortVersion != "" {
					entries = append(entries, *cur)
				}
				cur = nil
			}
		}
	}
}

func readElementText(dec *xml.Decoder) string {
	var sb strings.Builder
	for depth := 1; depth > 0; {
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

func SelectBestSparkleEntry(entries []SparkleEntry, macOSVer, arch string, includePrerelease bool) (SparkleEntry, bool) {
	var best SparkleEntry
	found := false

	for _, e := range entries {
		if !isMacOSEntry(e.EnclosureOS) ||
			!version.MeetsMinOS(macOSVer, e.MinimumSystemVersion) ||
			(e.MaximumSystemVersion != "" && macOSVer != "" && version.Compare(macOSVer, e.MaximumSystemVersion) > 0) ||
			!matchesArch(e, arch) ||
			(!includePrerelease && isSparklePrerelease(e)) {
			continue
		}
		if !found || version.CompareSparkle(best.ShortVersion, best.Version, e.ShortVersion, e.Version) < 0 {
			best, found = e, true
		}
	}
	return best, found
}

func isMacOSEntry(osAttr string) bool {
	low := strings.ToLower(strings.TrimSpace(osAttr))
	return low == "" || low == "macos" || low == "osx" || low == "darwin"
}

func isSparklePrerelease(e SparkleEntry) bool {
	if ch := strings.ToLower(strings.TrimSpace(e.Channel)); ch != "" && ch != "release" && ch != "stable" && ch != "default" {
		return true
	}
	return version.IsPrerelease(e.ShortVersion) || version.IsPrerelease(e.Version) || sparkleTitlePreRe.MatchString(e.Title)
}

func isSafeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func matchesArch(e SparkleEntry, arch string) bool {
	if arch == "" {
		return true
	}
	if hw := strings.ToLower(strings.TrimSpace(e.HardwareRequirements)); hw != "" {
		if arch == "arm64" && strings.Contains(hw, "x86") && !strings.Contains(hw, "arm64") {
			return false
		}
		if arch == "amd64" && strings.Contains(hw, "arm64") && !strings.Contains(hw, "x86") {
			return false
		}
	}

	lowURL := strings.ToLower(e.EnclosureURL)
	if lowURL == "" || strings.Contains(lowURL, "universal") {
		return true
	}
	hasArm := containsAny(lowURL, "arm64", "aarch64", "apple-silicon", "applesilicon")
	hasX86 := containsAny(lowURL, "x86_64", "x64", "amd64", "intel")
	return !(arch == "arm64" && hasX86 && !hasArm) && !(arch == "amd64" && hasArm && !hasX86)
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
