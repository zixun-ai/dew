package provider

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dew/internal/appscan"
)

func loadFixtureCatalog(t *testing.T) CaskCatalog {
	t.Helper()
	p := filepath.Join("..", "testdata", "cask_payload.jws.json.payload")
	cat := LoadCaskCatalogFromFiles(p, p+".index", nil)
	if !cat.Available {
		t.Fatalf("expected fixture catalog to load: %s", cat.UnavailableReason)
	}
	return cat
}

func TestCaskCatalogDisambiguationRules(t *testing.T) {
	cat := loadFixtureCatalog(t)
	if cat.GeneratedAt.Unix() != 1796205411 {
		t.Fatalf("GeneratedAt = %d, want 1796205411", cat.GeneratedAt.Unix())
	}

	// Rule 1: zap ownership (google-chrome) beats uninstall.quit bystander (wondershare-uniconverter);
	// @beta variant is skipped automatically.
	chrome, ambig, ok := cat.Resolve(appscan.AppBundle{
		Name: "Google Chrome", Path: "/Applications/Google Chrome.app", BundleID: "com.google.Chrome",
	})
	if !ok || chrome.Token != "google-chrome" || len(ambig) != 0 {
		t.Fatalf("Rule 1 Chrome: ok=%v token=%q ambig=%v", ok, chrome.Token, ambig)
	}

	// Rule 2: single Office component beats umbrella suites (microsoft-office / microsoft-office-businesspro).
	word, ambig, ok := cat.Resolve(appscan.AppBundle{
		Name: "Microsoft Word", Path: "/Applications/Microsoft Word.app", BundleID: "com.microsoft.Word",
	})
	if !ok || word.Token != "microsoft-word" || len(ambig) != 0 {
		t.Fatalf("Rule 2 Word: ok=%v token=%q ambig=%v", ok, word.Token, ambig)
	}

	teams, ambig, ok := cat.Resolve(appscan.AppBundle{
		Name: "Microsoft Teams", Path: "/Applications/Microsoft Teams.app", BundleID: "com.microsoft.teams2",
	})
	if !ok || teams.Token != "microsoft-teams" || len(ambig) != 0 {
		t.Fatalf("Rule 2 Teams: ok=%v token=%q ambig=%v", ok, teams.Token, ambig)
	}

	// Rule 3: exact .app bundle filename resolves chatgpt vs codex-app.
	chatgpt, ambig, ok := cat.Resolve(appscan.AppBundle{
		Name: "ChatGPT", Path: "/Applications/ChatGPT.app", BundleID: "com.openai.codex",
	})
	if !ok || chatgpt.Token != "chatgpt" || len(ambig) != 0 {
		t.Fatalf("Rule 3 ChatGPT: ok=%v token=%q ambig=%v", ok, chatgpt.Token, ambig)
	}
	codexApp, ambig, ok := cat.Resolve(appscan.AppBundle{
		Name: "Codex", Path: "/Applications/Codex.app", BundleID: "com.openai.codex",
	})
	if !ok || codexApp.Token != "codex-app" || len(ambig) != 0 {
		t.Fatalf("Rule 3 Codex: ok=%v token=%q ambig=%v", ok, codexApp.Token, ambig)
	}

	// Gemini must bind to google-gemini, never MacPaw's gemini; unknown bundle ID named Gemini.app must not bind.
	gem, ambig, ok := cat.Resolve(appscan.AppBundle{
		Name: "Gemini", Path: "/Applications/Gemini.app", BundleID: "com.google.GeminiMacOS",
	})
	if !ok || gem.Token != "google-gemini" || len(ambig) != 0 {
		t.Fatalf("Gemini: ok=%v token=%q ambig=%v", ok, gem.Token, ambig)
	}
	if _, _, ok := cat.Resolve(appscan.AppBundle{
		Name: "Gemini", Path: "/Applications/Gemini.app", BundleID: "com.example.not-macpaw",
	}); ok {
		t.Fatal("unmatched bundle ID named Gemini.app must never fuzzy-match MacPaw's gemini cask")
	}

	// Still ambiguous after all 3 rules -> must NOT bind and must surface candidates.
	_, ambig, ok = cat.Resolve(appscan.AppBundle{
		Name: "Shared", Path: "/Applications/Shared.app", BundleID: "com.example.ambiguous",
	})
	if ok || !slices.Equal(ambig, []string{"dup-one", "dup-two"}) {
		t.Fatalf("unresolved tie: ok=%v ambig=%v, want ok=false [dup-one dup-two]", ok, ambig)
	}

	// Two competing umbrella suites with no single-app component -> must remain ambiguous.
	_, ambig, ok = cat.Resolve(appscan.AppBundle{
		Name: "Microsoft Defender Shim", Path: "/Applications/Microsoft Defender Shim.app", BundleID: "com.microsoft.wdav.shim",
	})
	if ok || !slices.Equal(ambig, []string{"microsoft-office", "microsoft-office-businesspro"}) {
		t.Fatalf("dual suite tie: ok=%v ambig=%v", ok, ambig)
	}
}

func TestLoadCaskCatalogMissingOrMalformed(t *testing.T) {
	missing := LoadLocalCaskCatalog(t.TempDir(), nil)
	if missing.Available || missing.UnavailableReason == "" {
		t.Fatalf("expected unavailable with reason for missing dir, got %+v", missing)
	}

	dir := t.TempDir()
	badPayload := filepath.Join(dir, "bad.payload")
	badIndex := badPayload + ".index"
	_ = os.WriteFile(badPayload, []byte("not-valid\n"), 0o644)
	_ = os.WriteFile(badIndex, []byte(`{"version":99}`), 0o644)
	bad := LoadCaskCatalogFromFiles(badPayload, badIndex, nil)
	if bad.Available || bad.UnavailableReason == "" {
		t.Fatalf("expected unavailable for unsupported index version, got %+v", bad)
	}
}

func TestLoadLocalCaskCatalogPicksNewestPayload(t *testing.T) {
	cacheDir := t.TempDir()
	internalDir := filepath.Join(cacheDir, "api", "internal")
	if err := os.MkdirAll(internalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcPayload, err := os.ReadFile(filepath.Join("..", "testdata", "cask_payload.jws.json.payload"))
	if err != nil {
		t.Fatal(err)
	}
	srcIndex, err := os.ReadFile(filepath.Join("..", "testdata", "cask_payload.jws.json.payload.index"))
	if err != nil {
		t.Fatal(err)
	}

	// "monterey" sorts alphabetically before "sequoia", but "sequoia" has the newer mtime.
	oldP := filepath.Join(internalDir, "packages.arm64_monterey.jws.json.payload")
	newP := filepath.Join(internalDir, "packages.arm64_sequoia.jws.json.payload")
	for _, p := range []string{oldP, newP} {
		_ = os.WriteFile(p, srcPayload, 0o644)
		_ = os.WriteFile(p+".index", srcIndex, 0o644)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	newTime := time.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(oldP, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newP, newTime, newTime); err != nil {
		t.Fatal(err)
	}

	cat := LoadLocalCaskCatalog(cacheDir, nil)
	if !cat.Available {
		t.Fatalf("expected available catalog, got %s", cat.UnavailableReason)
	}
	if cat.PayloadPath != newP {
		t.Fatalf("picked %q, want newer payload %q", cat.PayloadPath, newP)
	}
}

// assertFilteredMatchesFull checks that a catalog parsed for one bundle ID resolves that ID
// exactly as the full catalog does, for every .app name its candidates install.
func assertFilteredMatchesFull(t *testing.T, payload string, full CaskCatalog) {
	t.Helper()
	for bid, toks := range full.ByBundleID {
		part := LoadCaskCatalogFromFiles(payload, payload+".index", []string{strings.ToUpper(bid)})
		if part.Count != full.Count {
			t.Fatalf("Count = %d with a filter, %d without", part.Count, full.Count)
		}
		paths := []string{""}
		for _, tok := range toks {
			for name := range full.Entries[tok].AppNames {
				paths = append(paths, "/Applications/"+name)
			}
		}
		for _, path := range paths {
			app := appscan.AppBundle{BundleID: bid, Path: path}
			wc, wa, wok := full.Resolve(app)
			gc, ga, gok := part.Resolve(app)
			if wc.Token != gc.Token || wok != gok || !slices.Equal(wa, ga) {
				t.Errorf("Resolve(%s, %q): filtered %q %v %v, full %q %v %v", bid, path, gc.Token, ga, gok, wc.Token, wa, wok)
			}
		}
	}
}

func TestFilteredCatalogResolvesLikeFull(t *testing.T) {
	p := filepath.Join("..", "testdata", "cask_payload.jws.json.payload")
	full := loadFixtureCatalog(t)
	if full.Count != len(full.Entries) || len(full.ByBundleID) == 0 {
		t.Fatalf("Count = %d, entries = %d, ids = %d", full.Count, len(full.Entries), len(full.ByBundleID))
	}
	assertFilteredMatchesFull(t, p, full)

	if none := LoadCaskCatalogFromFiles(p, p+".index", []string{"", "org.example.absent"}); len(none.Entries) != 0 {
		t.Errorf("parsed %d casks for IDs no cask mentions", len(none.Entries))
	}
}
