package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dew/internal/appscan"
	"dew/internal/execx"
	"dew/internal/model"
	"dew/internal/version"
)

var brewEnv = []string{
	"HOMEBREW_NO_AUTO_UPDATE=1",
	"HOMEBREW_NO_ENV_HINTS=1",
	"HOMEBREW_NO_ANALYTICS=1",
}

type BrewProvider struct {
	Timeout      time.Duration
	LookPathFunc func(string) (string, bool)
	RunFunc      func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewBrewProvider() *BrewProvider {
	return &BrewProvider{Timeout: 20 * time.Second, LookPathFunc: execx.LookPath, RunFunc: execx.Run}
}

func (p *BrewProvider) Name() model.Source { return model.SourceBrewCask }

func (p *BrewProvider) Check(ctx context.Context, opts Options) (res Result) {
	start := time.Now()
	res.Source = model.SourceBrewCask
	defer func() { res.Duration = time.Since(start) }()

	if _, ok := resolveLookPath(p.LookPathFunc)("brew"); !ok {
		res.Skipped = "brew CLI not found"
		return res
	}
	res.Available = true

	runOpts := execx.Options{Env: brewEnv, Timeout: resolveTimeout(p.Timeout, 20*time.Second)}
	run := resolveRunner(p.RunFunc)

	var (
		infoOut, outdatedOut execx.Result
		infoErr, outdatedErr error
		wg                   sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		infoOut, infoErr = run(ctx, runOpts, "brew", "info", "--json=v2", "--installed")
	}()
	go func() {
		defer wg.Done()
		outdatedOut, outdatedErr = run(ctx, runOpts, "brew", "outdated", "--json=v2", "--greedy")
	}()
	wg.Wait()

	if infoErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("brew info failed: %v", infoErr))
		return res
	}
	if outdatedErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("brew outdated failed: %v", outdatedErr))
	}

	items, warnings, err := ParseBrewJSON(infoOut.Stdout, outdatedOut.Stdout, opts.Apps)
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("parse brew json: %v", err))
		return res
	}
	res.Items = items
	res.Warnings = append(res.Warnings, warnings...)
	return res
}

func (p *BrewProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	pkg := cmp.Or(item.PackageID, item.Name)
	args := []string{"upgrade", pkg}
	if item.Source == model.SourceBrewCask {
		args = []string{"upgrade", "--cask", pkg}
	}
	cmdStr := "brew " + strings.Join(args, " ")
	action := model.UpgradeAction{
		ItemID: item.ID, Name: item.Name, Source: item.Source,
		Mode: model.UpgradeAuto, Command: cmdStr, DryRun: dryRun,
	}
	if dryRun {
		action.Message = "dry-run: would run " + cmdStr
		return action, nil
	}

	_, err := resolveRunner(p.RunFunc)(ctx, execx.Options{
		Env:     []string{"HOMEBREW_NO_ENV_HINTS=1", "HOMEBREW_NO_ANALYTICS=1"},
		Timeout: 10 * time.Minute,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	}, "brew", args...)
	if err != nil {
		return action, fmt.Errorf("%s failed: %w", cmdStr, err)
	}
	action.Executed = true
	action.Message = "upgraded via brew"
	return action, nil
}

type brewInfoPayload struct {
	Formulae []brewInfoFormula `json:"formulae"`
	Casks    []brewInfoCask    `json:"casks"`
}

type brewInfoFormula struct {
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Versions struct {
		Stable string `json:"stable"`
	} `json:"versions"`
	Installed []struct {
		Version            string `json:"version"`
		InstalledOnRequest bool   `json:"installed_on_request"`
	} `json:"installed"`
	Pinned   bool `json:"pinned"`
	Outdated bool `json:"outdated"`
}

type brewInfoCask struct {
	Token       string                       `json:"token"`
	Name        []string                     `json:"name"`
	Version     string                       `json:"version"`
	Installed   string                       `json:"installed"`
	Outdated    bool                         `json:"outdated"`
	AutoUpdates *bool                        `json:"auto_updates"`
	Artifacts   []map[string]json.RawMessage `json:"artifacts"`
}

type brewOutdatedPayload struct {
	Formulae []brewOutdatedEntry `json:"formulae"`
	Casks    []brewOutdatedEntry `json:"casks"`
}

type brewOutdatedEntry struct {
	Name              string   `json:"name"`
	InstalledVersions []string `json:"installed_versions"`
	CurrentVersion    string   `json:"current_version"`
	Pinned            bool     `json:"pinned"`
}

func ParseBrewJSON(infoRaw, outdatedRaw []byte, apps []appscan.AppBundle) ([]model.Item, []string, error) {
	var info brewInfoPayload
	if err := json.Unmarshal(infoRaw, &info); err != nil {
		return nil, nil, fmt.Errorf("decode brew info json: %w", err)
	}

	outFormula := make(map[string]brewOutdatedEntry)
	outCask := make(map[string]brewOutdatedEntry)
	var warnings []string

	if len(outdatedRaw) > 0 {
		var outdated brewOutdatedPayload
		if err := json.Unmarshal(outdatedRaw, &outdated); err != nil {
			warnings = append(warnings, fmt.Sprintf("decode brew outdated json: %v", err))
		} else {
			for _, f := range outdated.Formulae {
				outFormula[f.Name] = f
			}
			for _, c := range outdated.Casks {
				outCask[c.Name] = c
			}
		}
	}

	appByCanon := make(map[string]appscan.AppBundle, len(apps))
	appByBase := make(map[string]appscan.AppBundle, len(apps))
	appByBundle := make(map[string]appscan.AppBundle, len(apps))
	for _, a := range apps {
		appByCanon[a.CanonicalPath] = a
		appByBase[strings.ToLower(filepath.Base(a.Path))] = a
		if a.BundleID != "" {
			appByBundle[strings.ToLower(a.BundleID)] = a
		}
	}

	matchLocalApp := func(appPath string, quitIDs []string) (appscan.AppBundle, bool) {
		if appPath != "" {
			if a, ok := appByCanon[appscan.CanonicalPath(appPath)]; ok {
				return a, true
			}
			if a, ok := appByBase[strings.ToLower(filepath.Base(appPath))]; ok {
				return a, true
			}
		}
		for _, qid := range quitIDs {
			if a, ok := appByBundle[strings.ToLower(qid)]; ok {
				return a, true
			}
		}
		return appscan.AppBundle{}, false
	}

	items := make([]model.Item, 0, len(info.Casks)+len(info.Formulae))

	for _, c := range info.Casks {
		displayName := c.Token
		if len(c.Name) > 0 {
			displayName = cmp.Or(strings.TrimSpace(c.Name[0]), displayName)
		}
		curVer, latestVer := c.Installed, c.Version
		status := model.StatusUpToDate
		pinned := false

		if oe, ok := outCask[c.Token]; ok {
			if len(oe.InstalledVersions) > 0 {
				curVer = oe.InstalledVersions[len(oe.InstalledVersions)-1]
			}
			latestVer = cmp.Or(oe.CurrentVersion, latestVer)
			if oe.Pinned {
				pinned = true
				status = model.StatusPinned
			} else if curVer != latestVer {
				status = model.StatusOutdated
			}
		} else if c.Outdated {
			status = model.StatusOutdated
		}

		appPath, binPath, quitIDs := extractCaskPaths(c.Artifacts)
		var bundleID, curBuild string
		if app, ok := matchLocalApp(appPath, quitIDs); ok {
			bundleID, curBuild, appPath = app.BundleID, app.BuildVersion, app.Path
		}

		note := ""
		if c.AutoUpdates != nil && *c.AutoUpdates {
			note = "auto_updates"
		}
		status, note = guardBrewDowngrade(status, curVer, latestVer, note)

		items = append(items, model.Item{
			ID:             "brew-cask:" + c.Token,
			Name:           displayName,
			Source:         model.SourceBrewCask,
			PackageID:      c.Token,
			BundleID:       bundleID,
			AppPath:        appPath,
			BinaryPath:     binPath,
			CurrentVersion: curVer,
			LatestVersion:  latestVer,
			CurrentBuild:   curBuild,
			Status:         status,
			Pinned:         pinned,
			UpgradeMode:    model.UpgradeAuto,
			Note:           note,
		})
	}

	for _, f := range info.Formulae {
		var curVer string
		var onRequest bool
		if len(f.Installed) > 0 {
			last := f.Installed[len(f.Installed)-1]
			curVer, onRequest = last.Version, last.InstalledOnRequest
		}
		latestVer := f.Versions.Stable
		pinned := f.Pinned
		outdated := f.Outdated

		if oe, ok := outFormula[f.Name]; ok {
			if len(oe.InstalledVersions) > 0 {
				curVer = oe.InstalledVersions[len(oe.InstalledVersions)-1]
			}
			latestVer = cmp.Or(oe.CurrentVersion, latestVer)
			pinned = pinned || oe.Pinned
			outdated = true
		}

		status := model.StatusUpToDate
		if pinned {
			status = model.StatusPinned
		} else if outdated {
			status = model.StatusOutdated
		}

		note := ""
		if pinned {
			note = "brew pinned"
		} else if !onRequest {
			note = "dependency"
		}
		status, note = guardBrewDowngrade(status, curVer, latestVer, note)

		items = append(items, model.Item{
			ID:             "brew-formula:" + f.Name,
			Name:           f.Name,
			Source:         model.SourceBrewFormula,
			PackageID:      f.Name,
			CurrentVersion: curVer,
			LatestVersion:  latestVer,
			Status:         status,
			Pinned:         pinned,
			IsDependency:   !onRequest,
			UpgradeMode:    model.UpgradeAuto,
			Note:           note,
		})
	}

	return items, warnings, nil
}

func guardBrewDowngrade(status model.Status, curVer, latestVer, note string) (model.Status, string) {
	if status != model.StatusOutdated || !version.Parse(curVer).Valid || !version.Parse(latestVer).Valid {
		return status, note
	}
	if version.Compare(curVer, latestVer) >= 0 {
		return model.StatusUpToDate, joinNote(note, fmt.Sprintf("brew reports %s (not newer)", latestVer))
	}
	return status, note
}

func extractCaskPaths(artifacts []map[string]json.RawMessage) (appPath, binPath string, quitIDs []string) {
	for _, art := range artifacts {
		var target string
		if rawTarget, ok := art["target"]; ok {
			_ = json.Unmarshal(rawTarget, &target)
		}
		if rawApp, ok := art["app"]; ok && appPath == "" {
			if strings.HasSuffix(target, ".app") {
				appPath = target
			} else if first := firstAppArtifact(rawApp); first != "" {
				appPath = first
				if !filepath.IsAbs(first) {
					appPath = filepath.Join("/Applications", first)
				}
			}
		}
		if _, ok := art["binary"]; ok && binPath == "" && target != "" {
			binPath = target
		}
		if rawUninstall, ok := art["uninstall"]; ok {
			var entries []map[string]any
			if json.Unmarshal(rawUninstall, &entries) == nil {
				for _, e := range entries {
					quitIDs = append(quitIDs, extractStringSlice(e["quit"])...)
				}
			}
		}
	}
	return appPath, binPath, quitIDs
}

func firstAppArtifact(raw json.RawMessage) string {
	var appList []json.RawMessage
	if err := json.Unmarshal(raw, &appList); err != nil || len(appList) == 0 {
		return ""
	}
	var first string
	if err := json.Unmarshal(appList[0], &first); err != nil || !strings.HasSuffix(first, ".app") {
		return ""
	}
	return first
}
