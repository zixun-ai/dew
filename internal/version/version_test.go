package version

import "testing"

func TestCompare(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want int
	}{
		{"semver equal", "1.2.3", "1.2.3", 0},
		{"semver trailing zero", "1.2", "1.2.0", 0},
		{"semver patch bump", "1.2.3", "1.2.10", -1},
		{"v prefix stripped", "v1.4.6", "1.4.8", -1},
		{"V prefix equal", "V2.0.0", "2.0", 0},
		{"composite build bump", "1.2.3 (456)", "1.2.3 (457)", -1},
		{"composite short beats build", "1.2.3 (999)", "1.2.4 (10)", -1},
		{"date dot version", "20260107.1", "20260817.0", -1},
		{"date dash version", "2026-05-14", "2026-11-05", -1},
		{"prerelease less than release", "2.0.0-beta.1", "2.0.0", -1},
		{"alpha less than beta", "2.0.0-alpha.5", "2.0.0-beta.1", -1},
		{"beta less than rc", "2.0.0-beta.2", "2.0.0-rc.1", -1},
		{"rc number ordering", "2.0.0-rc.2", "2.0.0-rc.10", -1},
		{"compact prerelease", "1.0.0b1", "1.0.0rc1", -1},
		{"compact prerelease vs release", "1.0.0rc1", "1.0.0", -1},
		{"four segment apple build", "7043.0.93", "7043.1.2", -1},
		{"current newer than candidate", "4.4.0", "4.3.3", 1},
		{"brew revision bump from base", "78.3", "78.3_1", -1},
		{"brew revision increment", "0.7.6_3", "0.7.6_4", -1},
		{"brew revision base newer beats revision", "8.1.2_1", "9.1", -1},
		{"brew downgrade netpbm", "11.02.30", "10.86.51", 1},
		{"brew downgrade openssl", "3.6.3", "3.5.10", 1},
		{"brew cask comma build numeric order", "2.1.0,900", "2.1.0,1000", -1},
		{"brew cask comma short beats build", "2.1.0,9999", "2.2.0,1", -1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Compare(tc.a, tc.b); got != tc.want {
				t.Fatalf("Compare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestIsPrerelease(t *testing.T) {
	tests := []struct {
		v    string
		want bool
	}{
		{"1.2.3", false},
		{"2026-05-14", false},
		{"20260107.1", false},
		{"78.3_1", false},
		{"2.1.0,900", false},
		{"7.0.0_260812_01", false},
		{"1.2.3-beta.1", true},
		{"1.2.3-rc1", true},
		{"1.2.3b2", true},
		{"1.0.0-preview.4", true},
		{"0.40.0-nightly.20260501", true},
	}
	for _, tc := range tests {
		if got := IsPrerelease(tc.v); got != tc.want {
			t.Errorf("IsPrerelease(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestCompareSparkle(t *testing.T) {
	tests := []struct {
		name                           string
		curShort, curBuild, newS, newB string
		want                           int
	}{
		{"same short same build", "4.4.0", "7152", "4.4.0", "7152", 0},
		{"same short newer build", "1.0.0", "2256", "1.0.0", "2300", -1},
		{"newer short", "0.71.1", "163", "0.85.0", "190", -1},
		{"git hash build ignored when short matches", "1.5.0", "a1b2c3d", "1.5.0", "f9e8d7c", 0},
		{"build only feed", "", "163", "", "170", -1},
		{"installed newer", "4.4.0", "7152", "4.3.3", "7123", 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CompareSparkle(tc.curShort, tc.curBuild, tc.newS, tc.newB)
			if got != tc.want {
				t.Fatalf("CompareSparkle(%q,%q -> %q,%q) = %d, want %d",
					tc.curShort, tc.curBuild, tc.newS, tc.newB, got, tc.want)
			}
		})
	}
}

func TestMeetsMinOS(t *testing.T) {
	if !MeetsMinOS("15.4.1", "14.0") {
		t.Fatal("15.4.1 should satisfy minOS 14.0")
	}
	if !MeetsMinOS("15.4", "15.4.0") {
		t.Fatal("15.4 should satisfy minOS 15.4.0")
	}
	if MeetsMinOS("13.6", "14.0") {
		t.Fatal("13.6 must not satisfy minOS 14.0")
	}
	if !MeetsMinOS("15.4", "") {
		t.Fatal("empty minOS should always be satisfied")
	}
}

func TestCompareAppWithCask(t *testing.T) {
	tests := []struct {
		name           string
		short, build   string
		cask           string
		wantCmp        int
		wantComparable bool
	}{
		{"OneDrive outdated glued build", "26.213.1101", "26213.1101.0006", "26.213.1101.0008", -1, true},
		{"OneDrive already at latest cask version", "26.213.1101", "26213.1101.0008", "26.213.1101.0008", 0, true},
		{"OneDrive unalignable build cannot compare", "26.213.1101", "999", "26.213.1101.0008", 0, false},
		{"Microsoft Word up to date via build", "16.115.3", "16.115.26112915", "16.115.26112915", 0, true},
		{"Microsoft Outlook newer than stale cask", "16.115.3", "16.115.26112915", "16.115.26110837", 1, true},
		{"Google Earth Pro up to date via build", "7.3", "7.3.7.1327", "7.3.7.1327", 0, true},
		{"WeChat outdated via short", "4.2.0", "270390", "4.2.1.12", -1, true},
		{"Antigravity newer than stale cask", "2.38.0", "2.38.0", "2.37.0", 1, true},
		{"Unrelated build digits must not falsely align as glued major+minor", "1.2.3", "12.999", "1.2.4", -1, true},
		{"Nutstore placeholder 1.0/1.0 cannot compare", "1.0", "1.0", "6.4.8", 0, false},
		{"Placeholder 1/1 cannot compare", "1", "1", "2.0", 0, false},
		{"Real 1.0.0 app sees a 1.0.1 cask", "1.0.0", "1.0.0", "1.0.1", -1, true},
		{"Real 1.0.0 app matching its cask is up to date", "1.0.0", "1.0.0", "1.0.0", 0, true},
		{"Real 1.0 app sees a 1.1 cask", "1.0", "", "1.1", -1, true},
		{"Real 1.0 release with a distinct build still compares", "1.0", "42", "1.1", -1, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmpVal, _, ok := CompareAppWithCask(tc.short, tc.build, tc.cask)
			if ok != tc.wantComparable || (ok && cmpVal != tc.wantCmp) {
				t.Fatalf("CompareAppWithCask(%q, %q, %q) = (cmp=%d, ok=%v), want (cmp=%d, ok=%v)",
					tc.short, tc.build, tc.cask, cmpVal, ok, tc.wantCmp, tc.wantComparable)
			}
		})
	}
}
