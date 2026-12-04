package provider

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"dew/internal/appscan"
	"dew/internal/execx"
	"dew/internal/model"
)

var (
	// Matches: "497799835  Xcode (15.4 -> 16.0)"
	masOutdatedRe = regexp.MustCompile(`^\s*(\d+)\s+(.+?)\s+\(([^()]+?)\s*->\s*([^()]+?)\)\s*$`)
	// Matches: "497799835  Xcode  (15.4)"
	masListRe = regexp.MustCompile(`^\s*(\d+)\s+(.+?)\s+\(([^()]+?)\)\s*$`)
)

// MASProvider integrates with the Mac App Store via `mas` when installed.
type MASProvider struct {
	Timeout time.Duration
	RunFunc func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewMASProvider() *MASProvider {
	return &MASProvider{
		Timeout: 20 * time.Second,
		RunFunc: execx.Run,
	}
}

func (p *MASProvider) Name() model.Source {
	return model.SourceMAS
}

func (p *MASProvider) Check(ctx context.Context, opts Options) Result {
	start := time.Now()
	res := Result{Source: model.SourceMAS}

	if p.RunFunc == nil {
		if _, ok := execx.LookPath("mas"); !ok {
			res.Available = false
			res.Skipped = "mas CLI not found (install via 'brew install mas' to check App Store updates)"
			res.Duration = time.Since(start)
			return res
		}
	} else {
		// In live mode (NewMASProvider sets RunFunc = execx.Run), check LookPath too.
		if _, ok := execx.LookPath("mas"); !ok && isDefaultExecx(p.RunFunc) {
			res.Available = false
			res.Skipped = "mas CLI not found (install via 'brew install mas' to check App Store updates)"
			res.Duration = time.Since(start)
			return res
		}
	}
	res.Available = true

	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	runner := p.RunFunc
	if runner == nil {
		runner = execx.Run
	}

	listOut, listErr := runner(ctx, execx.Options{Timeout: timeout}, "mas", "list")
	if listErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("mas list failed: %v", listErr))
	}

	outdatedOut, outdatedErr := runner(ctx, execx.Options{Timeout: timeout}, "mas", "outdated")
	if outdatedErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("mas outdated failed: %v", outdatedErr))
	}

	res.Items = ParseMASOutput(listOut.Stdout, outdatedOut.Stdout, opts.Apps)
	res.Duration = time.Since(start)
	return res
}

func (p *MASProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	pkg := item.PackageID
	if pkg == "" {
		pkg = item.Name
	}
	cmdStr := "mas upgrade " + pkg
	action := model.UpgradeAction{
		ItemID:  item.ID,
		Name:    item.Name,
		Source:  model.SourceMAS,
		Mode:    model.UpgradeAuto,
		Command: cmdStr,
		DryRun:  dryRun,
	}
	if dryRun {
		action.Message = "dry-run: would run " + cmdStr
		return action, nil
	}

	runner := p.RunFunc
	if runner == nil {
		runner = execx.Run
	}
	_, err := runner(ctx, execx.Options{
		Timeout: 15 * time.Minute,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	}, "mas", "upgrade", pkg)
	if err != nil {
		return action, fmt.Errorf("%s failed: %w", cmdStr, err)
	}
	action.Executed = true
	action.Message = "upgraded via mas"
	return action, nil
}

// ParseMASOutput merges `mas list` and `mas outdated` output and enriches items from local _MASReceipt apps.
func ParseMASOutput(listRaw, outdatedRaw []byte, apps []appscan.AppBundle) []model.Item {
	masAppsByName := make(map[string]appscan.AppBundle)
	for _, a := range apps {
		if a.HasMASReceipt {
			masAppsByName[strings.ToLower(strings.TrimSpace(a.Name))] = a
		}
	}

	outdatedByID := make(map[string]struct {
		name, cur, latest string
	})
	for _, line := range strings.Split(string(outdatedRaw), "\n") {
		if m := masOutdatedRe.FindStringSubmatch(line); m != nil {
			outdatedByID[m[1]] = struct{ name, cur, latest string }{
				name:   strings.TrimSpace(m[2]),
				cur:    strings.TrimSpace(m[3]),
				latest: strings.TrimSpace(m[4]),
			}
		}
	}

	seen := make(map[string]bool)
	var items []model.Item

	for _, line := range strings.Split(string(listRaw), "\n") {
		m := masListRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		id := m[1]
		name := strings.TrimSpace(m[2])
		cur := strings.TrimSpace(m[3])
		seen[id] = true

		latest := cur
		status := model.StatusUpToDate
		if od, ok := outdatedByID[id]; ok {
			cur = od.cur
			latest = od.latest
			status = model.StatusOutdated
		}

		it := model.Item{
			ID:             "mas:" + id,
			Name:           name,
			Source:         model.SourceMAS,
			PackageID:      id,
			CurrentVersion: cur,
			LatestVersion:  latest,
			Status:         status,
			UpgradeMode:    model.UpgradeAuto,
		}
		if app, ok := masAppsByName[strings.ToLower(name)]; ok {
			it.BundleID = app.BundleID
			it.AppPath = app.Path
			it.CurrentBuild = app.BuildVersion
		}
		items = append(items, it)
	}

	// Include any outdated items not returned by `mas list` (e.g. if list failed).
	for id, od := range outdatedByID {
		if seen[id] {
			continue
		}
		it := model.Item{
			ID:             "mas:" + id,
			Name:           od.name,
			Source:         model.SourceMAS,
			PackageID:      id,
			CurrentVersion: od.cur,
			LatestVersion:  od.latest,
			Status:         model.StatusOutdated,
			UpgradeMode:    model.UpgradeAuto,
		}
		if app, ok := masAppsByName[strings.ToLower(od.name)]; ok {
			it.BundleID = app.BundleID
			it.AppPath = app.Path
			it.CurrentBuild = app.BuildVersion
		}
		items = append(items, it)
	}

	return items
}

func isDefaultExecx(fn func(context.Context, execx.Options, string, ...string) (execx.Result, error)) bool {
	return fmt.Sprintf("%p", fn) == fmt.Sprintf("%p", execx.Run)
}
