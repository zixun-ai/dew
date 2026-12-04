package appscan

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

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

func DefaultDirs() []string {
	dirs := []string{"/Applications"}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, "Applications"))
	}
	return dirs
}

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

	slices.SortFunc(apps, func(a, b AppBundle) int {
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return apps
}

func InspectApp(appPath string) AppBundle {
	app := AppBundle{
		Name:          strings.TrimSuffix(filepath.Base(appPath), ".app"),
		Path:          appPath,
		CanonicalPath: CanonicalPath(appPath),
	}

	if _, err := os.Stat(filepath.Join(appPath, "Contents", "_MASReceipt", "receipt")); err == nil {
		app.HasMASReceipt = true
	}

	data, err := os.ReadFile(filepath.Join(appPath, "Contents", "Info.plist"))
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
	app.HasPublicED = strVal(dict["SUPublicEDKey"]) != ""

	if dn := strVal(dict["CFBundleDisplayName"]); dn != "" {
		app.Name = dn
	} else if bn := strVal(dict["CFBundleName"]); bn != "" && len(bn) <= 40 && !strings.Contains(bn, ".") {
		// Skip dotted CFBundleName values that look like internal target identifiers.
		app.Name = bn
	}

	return app
}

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
		return strconv.FormatInt(x, 10)
	default:
		return ""
	}
}
