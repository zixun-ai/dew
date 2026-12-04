package appscan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// AppBundle represents metadata parsed from a macOS .app bundle.
type AppBundle struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	CanonicalPath string `json:"canonical_path"`
	BundleID      string `json:"bundle_id"`
	ShortVersion  string `json:"short_version"`
	BuildVersion  string `json:"build_version"`
	SUFeedURL     string `json:"su_feed_url,omitempty"`
	HasMASReceipt bool   `json:"has_mas_receipt"`
	HasPublicED   bool   `json:"has_public_ed"`
	PermissionErr string `json:"permission_err,omitempty"`
	ParseErr      string `json:"parse_err,omitempty"`
}

// DefaultDirs returns standard macOS application directories (/Applications and ~/Applications).
func DefaultDirs() []string {
	dirs := []string{"/Applications"}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	return dirs
}

// Scan discovers .app bundles across the given directories (non-recursive top level,
// matching standard macOS /Applications layout).
func Scan(dirs []string) []AppBundle {
	seen := make(map[string]struct{})
	var apps []AppBundle

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".app") {
				continue
			}
			fullPath := filepath.Join(dir, entry.Name())
			canon := CanonicalPath(fullPath)
			if _, dup := seen[canon]; dup {
				continue
			}
			seen[canon] = struct{}{}
			apps = append(apps, InspectApp(fullPath))
		}
	}

	sort.Slice(apps, func(i, j int) bool {
		return strings.ToLower(apps[i].Name) < strings.ToLower(apps[j].Name)
	})
	return apps
}

// InspectApp reads Info.plist and _MASReceipt metadata from a single .app bundle.
func InspectApp(appPath string) AppBundle {
	baseName := strings.TrimSuffix(filepath.Base(appPath), ".app")
	app := AppBundle{
		Name:          baseName,
		Path:          appPath,
		CanonicalPath: CanonicalPath(appPath),
	}

	receiptPath := filepath.Join(appPath, "Contents", "_MASReceipt", "receipt")
	if _, err := os.Stat(receiptPath); err == nil {
		app.HasMASReceipt = true
	}

	plistPath := filepath.Join(appPath, "Contents", "Info.plist")
	data, err := os.ReadFile(plistPath)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			app.PermissionErr = err.Error()
		} else {
			app.ParseErr = err.Error()
		}
		return app
	}

	dict, err := parsePlistDict(data)
	if err != nil {
		app.ParseErr = err.Error()
		return app
	}

	app.BundleID = strVal(dict["CFBundleIdentifier"])
	app.ShortVersion = strVal(dict["CFBundleShortVersionString"])
	app.BuildVersion = strVal(dict["CFBundleVersion"])
	app.SUFeedURL = strings.TrimSpace(strVal(dict["SUFeedURL"]))
	if strVal(dict["SUPublicEDKey"]) != "" {
		app.HasPublicED = true
	}

	if dn := strVal(dict["CFBundleDisplayName"]); dn != "" {
		app.Name = dn
	} else if bn := strVal(dict["CFBundleName"]); bn != "" && len(bn) <= 40 {
		// Prefer base folder name when CFBundleName looks like an internal target identifier.
		if !strings.Contains(bn, ".") {
			app.Name = bn
		}
	}

	return app
}

// CanonicalPath resolves symlinks and cleans a path for reliable cross-source matching.
func CanonicalPath(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	return clean
}

func strVal(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return fmt.Sprintf("%d", x)
	default:
		return ""
	}
}
