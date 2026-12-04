package provider

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"dew/internal/appscan"
	"dew/internal/cache"
	"dew/internal/execx"
	"dew/internal/model"
)

var (
	// e.g. "497799835  Xcode (15.4 -> 16.0)"
	masOutdatedRe = regexp.MustCompile(`^\s*(\d+)\s+(.+?)\s+\(([^()]+?)\s*->\s*([^()]+?)\)\s*$`)
	// e.g. "497799835  Xcode  (15.4)"
	masListRe = regexp.MustCompile(`^\s*(\d+)\s+(.+?)\s+\(([^()]+?)\)\s*$`)
)

// masOutdatedTTL matches the HTTP cache freshness window.
const masOutdatedTTL = 5 * time.Minute

type MASProvider struct {
	Timeout time.Duration
	// CacheDir holds the cached `mas outdated` output, which takes seconds because it
	// queries the App Store; "" disables the cache.
	CacheDir     string
	LookPathFunc func(string) (string, bool)
	RunFunc      func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewMASProvider() *MASProvider {
	return &MASProvider{
		Timeout:      20 * time.Second,
		CacheDir:     filepath.Dir(cache.DefaultDir()),
		LookPathFunc: execx.LookPath,
		RunFunc:      execx.Run,
	}
}

func (p *MASProvider) Name() model.Source { return model.SourceMAS }

func (p *MASProvider) Check(ctx context.Context, opts Options) (res Result) {
	start := time.Now()
	res.Source = model.SourceMAS
	defer func() { res.Duration = time.Since(start) }()

	if _, ok := resolveLookPath(p.LookPathFunc)("mas"); !ok {
		res.Skipped = "mas CLI not found (install via 'brew install mas' to check App Store updates)"
		return res
	}
	res.Available = true

	runOpts := execx.Options{Timeout: resolveTimeout(p.Timeout, 20*time.Second)}
	run := resolveRunner(p.RunFunc)

	listOut, listErr := run(ctx, runOpts, "mas", "list")
	if listErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("mas list failed: %v", listErr))
	}
	// The cache is keyed on the `mas list` output, so installing, removing or updating
	// any App Store app (from dew or anywhere else) invalidates it.
	listKey := ""
	if listErr == nil {
		sum := sha256.Sum256(listOut.Stdout)
		listKey = hex.EncodeToString(sum[:])
	}
	outdated, cached := p.loadOutdated(listKey, opts.NoCache)
	var outdatedErr error
	if !cached {
		var out execx.Result
		out, outdatedErr = run(ctx, runOpts, "mas", "outdated")
		outdated = out.Stdout
		if outdatedErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("mas outdated failed: %v", outdatedErr))
		} else if listKey != "" {
			p.saveOutdated(listKey, outdated)
		}
	}

	res.Items = ParseMASOutput(listOut.Stdout, outdated, opts.Apps)
	if outdatedErr != nil {
		markUnverified(res.Items, "update status unknown: mas outdated failed")
	}
	return res
}

// markUnverified turns items that only look up to date, because the outdated
// list could not be read, into errors so a failed lookup never hides an update.
func markUnverified(items []model.Item, reason string) {
	for i := range items {
		if items[i].Status == model.StatusUpToDate {
			items[i].Status, items[i].LatestVersion, items[i].Error = model.StatusError, "", reason
		}
	}
}

func (p *MASProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	pkg := cmp.Or(item.PackageID, item.Name)
	cmdStr := "mas upgrade " + pkg
	action := model.UpgradeAction{
		ItemID: item.ID, Name: item.Name, Source: model.SourceMAS,
		Mode: model.UpgradeAuto, Command: cmdStr, DryRun: dryRun,
	}
	if dryRun {
		action.Message = "dry-run: would run " + cmdStr
		return action, nil
	}

	_, err := resolveRunner(p.RunFunc)(ctx, execx.Options{
		Timeout: 15 * time.Minute,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	}, "mas", "upgrade", pkg)
	if err != nil {
		return action, fmt.Errorf("%s failed: %w", cmdStr, err)
	}
	if p.CacheDir != "" {
		_ = os.Remove(p.outdatedCachePath())
	}
	action.Executed = true
	action.Message = "upgraded via mas"
	return action, nil
}

type masOutdatedEntry struct {
	ListSHA256 string    `json:"list_sha256"`
	FetchedAt  time.Time `json:"fetched_at"`
	Stdout     []byte    `json:"stdout"`
}

func (p *MASProvider) outdatedCachePath() string {
	return filepath.Join(p.CacheDir, "mas-outdated.json")
}

// loadOutdated returns cached `mas outdated` output that is younger than
// masOutdatedTTL and was recorded for the same `mas list` output.
func (p *MASProvider) loadOutdated(listKey string, noCache bool) ([]byte, bool) {
	if noCache || p.CacheDir == "" || listKey == "" {
		return nil, false
	}
	data, err := os.ReadFile(p.outdatedCachePath())
	if err != nil {
		return nil, false
	}
	var e masOutdatedEntry
	if json.Unmarshal(data, &e) != nil || e.ListSHA256 != listKey {
		return nil, false
	}
	if age := time.Since(e.FetchedAt); age < 0 || age >= masOutdatedTTL {
		return nil, false
	}
	return e.Stdout, true
}

// saveOutdated writes the entry atomically; a failed write only costs the next run a refetch.
func (p *MASProvider) saveOutdated(listKey string, stdout []byte) {
	if p.CacheDir == "" || os.MkdirAll(p.CacheDir, 0o755) != nil {
		return
	}
	data, err := json.Marshal(masOutdatedEntry{ListSHA256: listKey, FetchedAt: time.Now(), Stdout: stdout})
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(p.CacheDir, ".tmp-mas-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	if cerr := tmp.Close(); werr != nil || cerr != nil || os.Rename(tmp.Name(), p.outdatedCachePath()) != nil {
		_ = os.Remove(tmp.Name())
	}
}

func ParseMASOutput(listRaw, outdatedRaw []byte, apps []appscan.AppBundle) []model.Item {
	masAppsByName := make(map[string]appscan.AppBundle)
	for _, a := range apps {
		if a.HasMASReceipt {
			masAppsByName[strings.ToLower(strings.TrimSpace(a.Name))] = a
		}
	}

	type masOutdated struct{ name, cur, latest string }
	outdatedByID := make(map[string]masOutdated)
	for _, line := range strings.Split(string(outdatedRaw), "\n") {
		if m := masOutdatedRe.FindStringSubmatch(line); m != nil {
			outdatedByID[m[1]] = masOutdated{
				name:   strings.TrimSpace(m[2]),
				cur:    strings.TrimSpace(m[3]),
				latest: strings.TrimSpace(m[4]),
			}
		}
	}

	seen := make(map[string]bool)
	var items []model.Item
	addItem := func(id, name, cur, latest string, status model.Status) {
		it := model.Item{
			ID: "mas:" + id, Name: name, Source: model.SourceMAS, PackageID: id,
			CurrentVersion: cur, LatestVersion: latest, Status: status, UpgradeMode: model.UpgradeAuto,
		}
		if app, ok := masAppsByName[strings.ToLower(name)]; ok {
			it.BundleID, it.AppPath, it.CurrentBuild = app.BundleID, app.Path, app.BuildVersion
		}
		items = append(items, it)
	}

	for _, line := range strings.Split(string(listRaw), "\n") {
		m := masListRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		id, name, cur := m[1], strings.TrimSpace(m[2]), strings.TrimSpace(m[3])
		seen[id] = true
		latest, status := cur, model.StatusUpToDate
		if od, ok := outdatedByID[id]; ok {
			cur, latest, status = od.cur, od.latest, model.StatusOutdated
		}
		addItem(id, name, cur, latest, status)
	}

	// Include any outdated items not returned by `mas list` (e.g. if list failed).
	for id, od := range outdatedByID {
		if !seen[id] {
			addItem(id, od.name, od.cur, od.latest, model.StatusOutdated)
		}
	}
	return items
}
