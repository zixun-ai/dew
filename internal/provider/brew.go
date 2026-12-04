package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dew/internal/appscan"
	"dew/internal/execx"
	"dew/internal/model"
	"dew/internal/version"
)

var brewEnv = []string{
	"HOMEBREW_NO_AUTO_UPDATE=1",
	"HOMEBREW_NO_ENV_HINTS=1",
}

// BrewProvider inspects and upgrades Homebrew formulae and casks via JSON v2 APIs.
type BrewProvider struct {
	Timeout time.Duration
	RunFunc func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error)
}

func NewBrewProvider() *BrewProvider {
	return &BrewProvider{
		Timeout: 20 * time.Second,
		RunFunc: execx.Run,
	}
}

func (p *BrewProvider) Name() model.Source {
	return model.SourceBrewCask
}

func (p *BrewProvider) runner() func(context.Context, execx.Options, string, ...string) (execx.Result, error) {
	if p.RunFunc != nil {
		return p.RunFunc
	}
	return execx.Run
}

func (p *BrewProvider) Check(ctx context.Context, opts Options) Result {
	start := time.Now()
	res := Result{Source: model.SourceBrewCask}

	if p.RunFunc == nil {
		if _, ok := execx.LookPath("brew"); !ok {
			res.Available = false
			res.Skipped = "brew CLI not found"
			res.Duration = time.Since(start)
			return res
		}
	}
	res.Available = true

	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}

	infoOut, infoErr := p.runner()(ctx, execx.Options{Env: brewEnv, Timeout: timeout},
		"brew", "info", "--json=v2", "--installed")
	if infoErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("brew info failed: %v", infoErr))
		res.Duration = time.Since(start)
		return res
	}

	outdatedOut, outdatedErr := p.runner()(ctx, execx.Options{Env: brewEnv, Timeout: timeout},
		"brew", "outdated", "--json=v2", "--greedy")
	if outdatedErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("brew outdated failed: %v", outdatedErr))
	}

	items, warnings, err := ParseBrewJSON(infoOut.Stdout, outdatedOut.Stdout, opts.Apps)
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("parse brew json: %v", err))
		res.Duration = time.Since(start)
		return res
	}
	res.Items = items
	res.Warnings = append(res.Warnings, warnings...)
	res.Duration = time.Since(start)
	return res
}

func (p *BrewProvider) Upgrade(ctx context.Context, item model.Item, dryRun bool) (model.UpgradeAction, error) {
	pkg := item.PackageID
	if pkg == "" {
		pkg = item.Name
	}
	args := []string{"upgrade"}
	if item.Source == model.SourceBrewCask {
		args = append(args, "--cask", pkg)
	} else {
		args = append(args, pkg)
	}
	cmdStr := "brew " + strings.Join(args, " ")
	action := model.UpgradeAction{
		ItemID:  item.ID,
		Name:    item.Name,
		Source:  item.Source,
		Mode:    model.UpgradeAuto,
		Command: cmdStr,
		DryRun:  dryRun,
	}
	if dryRun {
		action.Message = "dry-run: would run " + cmdStr
		return action, nil
	}

	_, err := p.runner()(ctx, execx.Options{
		Env:     []string{"HOMEBREW_NO_ENV_HINTS=1"},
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
	Token       string                      `json:"token"`
	Name        []string                    `json:"name"`
	Version     string                      `json:"version"`
	Installed   string                      `json:"installed"`
	Outdated    bool                        `json:"outdated"`
	AutoUpdates *bool                       `json:"auto_updates"`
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

// ParseBrewJSON parses `brew info --json=v2 --installed` and `brew outdated --json=v2 --greedy`
// into canonical model.Item records, enriching casks with local .app BundleIDs.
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

	items := make([]model.Item, 0, len(info.Casks)+len(info.Formulae))

	for _, c := range info.Casks {
		displayName := c.Token
		if len(c.Name) > 0 && strings.TrimSpace(c.Name[0]) != "" {
			displayName = strings.TrimSpace(c.Name[0])
		}
		curVer := c.Installed
		latestVer := c.Version
		status := model.StatusUpToDate
		pinned := false

		if oe, ok := outCask[c.Token]; ok {
			if len(oe.InstalledVersions) > 0 {
				curVer = oe.InstalledVersions[len(oe.InstalledVersions)-1]
			}
			if oe.CurrentVersion != "" {
				latestVer = oe.CurrentVersion
			}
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
		bundleID := ""
		curBuild := ""
		if appPath != "" {
			canon := appscan.CanonicalPath(appPath)
			if app, ok := appByCanon[canon]; ok {
				bundleID = app.BundleID
				curBuild = app.BuildVersion
				appPath = app.Path
			} else if app, ok := appByBase[strings.ToLower(filepath.Base(appPath))]; ok {
				bundleID = app.BundleID
				curBuild = app.BuildVersion
				appPath = app.Path
			}
		}
		if bundleID == "" {
			for _, qid := range quitIDs {
				if app, ok := appByBundle[strings.ToLower(qid)]; ok {
					bundleID = app.BundleID
					curBuild = app.BuildVersion
					appPath = app.Path
					break
				}
			}
		}

		var notes []string
		if c.AutoUpdates != nil && *c.AutoUpdates {
			notes = append(notes, "auto_updates")
		}
		note := strings.Join(notes, ", ")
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
		curVer := ""
		onRequest := false
		if len(f.Installed) > 0 {
			last := f.Installed[len(f.Installed)-1]
			curVer = last.Version
			onRequest = last.InstalledOnRequest
		}
		latestVer := f.Versions.Stable
		status := model.StatusUpToDate
		pinned := f.Pinned

		if oe, ok := outFormula[f.Name]; ok {
			if len(oe.InstalledVersions) > 0 {
				curVer = oe.InstalledVersions[len(oe.InstalledVersions)-1]
			}
			if oe.CurrentVersion != "" {
				latestVer = oe.CurrentVersion
			}
			if oe.Pinned {
				pinned = true
			}
			if pinned {
				status = model.StatusPinned
			} else {
				status = model.StatusOutdated
			}
		} else if f.Outdated {
			if pinned {
				status = model.StatusPinned
			} else {
				status = model.StatusOutdated
			}
		} else if pinned {
			status = model.StatusPinned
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
			UpgradeMode:    model.UpgradeAuto,
			Note:           note,
		})
	}

	return items, warnings, nil
}

func guardBrewDowngrade(status model.Status, curVer, latestVer, note string) (model.Status, string) {
	if status != model.StatusOutdated {
		return status, note
	}
	if !version.Parse(curVer).Valid || !version.Parse(latestVer).Valid {
		return status, note
	}
	if version.Compare(curVer, latestVer) >= 0 {
		return model.StatusUpToDate, joinNote(note, fmt.Sprintf("brew reports %s (not newer)", latestVer))
	}
	return status, note
}

func extractCaskPaths(artifacts []map[string]json.RawMessage) (appPath, binPath string, quitIDs []string) {
	for _, art := range artifacts {
		if rawApp, ok := art["app"]; ok && appPath == "" {
			if rawTarget, hasTarget := art["target"]; hasTarget {
				var target string
				if err := json.Unmarshal(rawTarget, &target); err == nil && strings.HasSuffix(target, ".app") {
					appPath = target
				}
			}
			if appPath == "" {
				var appList []json.RawMessage
				if err := json.Unmarshal(rawApp, &appList); err == nil && len(appList) > 0 {
					var first string
					if err := json.Unmarshal(appList[0], &first); err == nil && strings.HasSuffix(first, ".app") {
						if filepath.IsAbs(first) {
							appPath = first
						} else {
							appPath = filepath.Join("/Applications", first)
						}
					}
				}
			}
		}
		if _, ok := art["binary"]; ok && binPath == "" {
			if rawTarget, hasTarget := art["target"]; hasTarget {
				var target string
				if err := json.Unmarshal(rawTarget, &target); err == nil && target != "" {
					binPath = target
				}
			}
		}
		if rawUninstall, ok := art["uninstall"]; ok {
			var entries []map[string]json.RawMessage
			if err := json.Unmarshal(rawUninstall, &entries); err == nil {
				for _, e := range entries {
					if rawQuit, hasQuit := e["quit"]; hasQuit {
						var single string
						if err := json.Unmarshal(rawQuit, &single); err == nil && single != "" {
							quitIDs = append(quitIDs, single)
						} else {
							var multi []string
							if err := json.Unmarshal(rawQuit, &multi); err == nil {
								quitIDs = append(quitIDs, multi...)
							}
						}
					}
				}
			}
		}
	}
	return appPath, binPath, quitIDs
}
