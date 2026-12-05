package model

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// `dew check --json` is a public contract. Within schema_version 1, fields may be
// added but never renamed, removed, or retyped; changing that needs version 2.
func TestJSONSchemaV1IsStable(t *testing.T) {
	if SchemaVersion != 1 {
		t.Fatalf("SchemaVersion = %d: bumping it breaks every consumer; add fields instead", SchemaVersion)
	}
	v1 := map[reflect.Type][]string{
		reflect.TypeFor[CheckReport](): {"schema_version:int", "generated_at:Time", "summary:Summary",
			"items:[]model.Item", "providers:[]model.ProviderDiag"},
		reflect.TypeFor[Summary](): {"scanned:int", "outdated:int", "up_to_date:int", "pinned:int", "errors:int"},
		reflect.TypeFor[Item](): {"id:string", "name:string", "source:Source",
			"secondary_sources:[]model.Source", "package_id:string", "bundle_id:string", "app_path:string",
			"binary_path:string", "current_version:string", "latest_version:string", "current_build:string",
			"latest_build:string", "status:Status", "pinned:bool", "is_dependency:bool",
			"upgrade_mode:UpgradeMode", "release_url:string", "download_url:string", "upgrade_hint:string",
			"note:string", "error:string"},
		reflect.TypeFor[ProviderDiag](): {"source:Source", "available:bool", "skipped:string",
			"duration_ms:int64", "warnings:[]string"},
		reflect.TypeFor[UpgradeAction](): {"item_id:string", "name:string", "source:Source", "mode:UpgradeMode",
			"command:string", "opened:string", "dry_run:bool", "executed:bool", "message:string"},
	}
	for typ, want := range v1 {
		var have []string
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			tn := f.Type.Name()
			if tn == "" {
				tn = f.Type.String()
			}
			have = append(have, name+":"+tn)
		}
		for _, w := range want {
			if !slices.Contains(have, w) {
				t.Errorf("%s lost or retyped JSON field %q (have %v)", typ.Name(), w, have)
			}
		}
	}
	enums := map[string][]string{
		"source":       {string(SourceBrewCask), string(SourceBrewFormula), string(SourceMAS), string(SourceSparkle), string(SourceRegistry)},
		"status":       {string(StatusOutdated), string(StatusUpToDate), string(StatusPinned), string(StatusError)},
		"upgrade_mode": {string(UpgradeAuto), string(UpgradeManual)},
	}
	wantEnums := map[string][]string{
		"source":       {"brew-cask", "brew-formula", "mas", "sparkle", "registry"},
		"status":       {"outdated", "up_to_date", "pinned", "error"},
		"upgrade_mode": {"auto", "manual"},
	}
	for k, w := range wantEnums {
		if !slices.Equal(enums[k], w) {
			t.Errorf("%s values = %v, want %v", k, enums[k], w)
		}
	}
}
