package model

import "time"

const SchemaVersion = 1

type Source string

const (
	SourceBrewCask    Source = "brew-cask"
	SourceBrewFormula Source = "brew-formula"
	SourceMAS         Source = "mas"
	SourceSparkle     Source = "sparkle"
	SourceRegistry    Source = "registry"
)

type Status string

const (
	StatusOutdated Status = "outdated"
	StatusUpToDate Status = "up_to_date"
	StatusPinned   Status = "pinned"
	StatusError    Status = "error"
)

type UpgradeMode string

const (
	UpgradeAuto   UpgradeMode = "auto"
	UpgradeManual UpgradeMode = "manual"
)

type Item struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Source           Source      `json:"source"`
	SecondarySources []Source    `json:"secondary_sources,omitempty"`
	PackageID        string      `json:"package_id,omitempty"`
	BundleID         string      `json:"bundle_id,omitempty"`
	AppPath          string      `json:"app_path,omitempty"`
	BinaryPath       string      `json:"binary_path,omitempty"`
	CurrentVersion   string      `json:"current_version"`
	LatestVersion    string      `json:"latest_version"`
	CurrentBuild     string      `json:"current_build,omitempty"`
	LatestBuild      string      `json:"latest_build,omitempty"`
	Status           Status      `json:"status"`
	Pinned           bool        `json:"pinned"`
	IsDependency     bool        `json:"is_dependency,omitempty"`
	UpgradeMode      UpgradeMode `json:"upgrade_mode"`
	ReleaseURL       string      `json:"release_url,omitempty"`
	DownloadURL      string      `json:"download_url,omitempty"`
	UpgradeHint      string      `json:"upgrade_hint,omitempty"`
	Note             string      `json:"note,omitempty"`
	Error            string      `json:"error,omitempty"`
}

type Summary struct {
	Scanned  int `json:"scanned"`
	Outdated int `json:"outdated"`
	UpToDate int `json:"up_to_date"`
	Pinned   int `json:"pinned"`
	Errors   int `json:"errors"`
}

type ProviderDiag struct {
	Source     Source   `json:"source"`
	Available  bool     `json:"available"`
	Skipped    string   `json:"skipped,omitempty"`
	DurationMS int64    `json:"duration_ms"`
	Warnings   []string `json:"warnings,omitempty"`
}

type CheckReport struct {
	SchemaVersion int            `json:"schema_version"`
	GeneratedAt   time.Time      `json:"generated_at"`
	Summary       Summary        `json:"summary"`
	Items         []Item         `json:"items"`
	Providers     []ProviderDiag `json:"providers"`
}

type UpgradeAction struct {
	ItemID   string      `json:"item_id"`
	Name     string      `json:"name"`
	Source   Source      `json:"source"`
	Mode     UpgradeMode `json:"mode"`
	Command  string      `json:"command,omitempty"`
	Opened   string      `json:"opened,omitempty"`
	DryRun   bool        `json:"dry_run"`
	Executed bool        `json:"executed"`
	Message  string      `json:"message,omitempty"`
}
