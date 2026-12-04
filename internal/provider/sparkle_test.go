package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dew/internal/appscan"
	"dew/internal/cache"
	"dew/internal/execx"
	"dew/internal/model"
)

func TestSparkleAppcastFixtureFiltering(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "sparkle_appcast.xml"))
	if err != nil {
		t.Fatal(err)
	}

	entries, err := ParseAppcast(raw)
	if err != nil {
		t.Fatalf("ParseAppcast: %v", err)
	}
	if len(entries) != 6 {
		t.Fatalf("len(entries) = %d, want 6", len(entries))
	}

	// On arm64 macOS 15.4 without prereleases: must pick 2.5.0 (skipping 3.0-beta, 2.9 minOS 99, 2.6 x86_64, 9.0 windows).
	best, ok := SelectBestSparkleEntry(entries, "15.4", "arm64", false)
	if !ok {
		t.Fatal("expected compatible entry")
	}
	if best.ShortVersion != "2.5.0" || best.Version != "2500" {
		t.Fatalf("arm64 stable best = %+v, want 2.5.0 (2500)", best)
	}
	if best.EdSignature != "abc123==" || best.ReleaseNotesLink != "https://example.com/notes/2.5.0" {
		t.Fatalf("missing signature/releaseNotesLink: %+v", best)
	}

	// On amd64 macOS 15.4 without prereleases: should pick 2.6.0 Intel.
	bestX86, ok := SelectBestSparkleEntry(entries, "15.4", "amd64", false)
	if !ok || bestX86.ShortVersion != "2.6.0" {
		t.Fatalf("amd64 stable best = %+v, want 2.6.0", bestX86)
	}

	// With includePrerelease=true on arm64: should pick 3.0.0-beta.1.
	bestPre, ok := SelectBestSparkleEntry(entries, "15.4", "arm64", true)
	if !ok || bestPre.ShortVersion != "3.0.0-beta.1" {
		t.Fatalf("arm64 prerelease best = %+v, want 3.0.0-beta.1", bestPre)
	}

	// On macOS 12.6: 2.5.0 requires 13.0, so Sparkle 1 enclosure entry 2.4.0 is picked.
	bestOldOS, ok := SelectBestSparkleEntry(entries, "12.6", "arm64", false)
	if !ok || bestOldOS.ShortVersion != "2.4.0" || bestOldOS.Version != "2400" {
		t.Fatalf("macOS 12.6 best = %+v, want Sparkle 1 entry 2.4.0 (2400)", bestOldOS)
	}
}

func TestSparkleDeltasDoNotOverwriteMainEnclosure(t *testing.T) {
	xmlData := []byte(`<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0" xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle">
  <channel>
    <item>
      <title>Version 2.0.0 - Alphabetical sort &amp; image preview fix</title>
      <sparkle:version>200</sparkle:version>
      <sparkle:shortVersionString>2.0.0</sparkle:shortVersionString>
      <enclosure url="https://example.com/App-2.0.0.dmg" sparkle:os="macos" sparkle:edSignature="mainSig==" />
      <sparkle:deltas>
        <enclosure url="https://example.com/App-2.0.0-from-190.delta" sparkle:deltaFrom="190" sparkle:version="200" />
      </sparkle:deltas>
    </item>
  </channel>
</rss>`)

	entries, err := ParseAppcast(xmlData)
	if err != nil {
		t.Fatalf("ParseAppcast: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("len(entries) = %d, want 1", len(entries))
	}
	if entries[0].EnclosureURL != "https://example.com/App-2.0.0.dmg" {
		t.Fatalf("delta overwrote main enclosure URL: got %q", entries[0].EnclosureURL)
	}
	// Stable release mentioning "Alphabetical" and "preview" in title must NOT be misclassified as prerelease.
	best, ok := SelectBestSparkleEntry(entries, "15.4", "arm64", false)
	if !ok || best.ShortVersion != "2.0.0" {
		t.Fatalf("stable release wrongly filtered as prerelease: ok=%v best=%+v", ok, best)
	}
}

func TestSparkleUpgradeRejectsNonHTTPURL(t *testing.T) {
	called := false
	p := &SparkleProvider{
		RunFunc: func(ctx context.Context, opts execx.Options, name string, args ...string) (execx.Result, error) {
			called = true
			return execx.Result{}, nil
		},
	}
	_, err := p.Upgrade(context.Background(), model.Item{
		ID:          "sparkle:evil",
		Name:        "Evil",
		Source:      model.SourceSparkle,
		DownloadURL: "file:///Applications/Calculator.app",
	}, false)
	if err == nil {
		t.Fatal("expected error for non-http(s) download URL, got nil")
	}
	if called {
		t.Fatal("open must never be invoked for non-http(s) URL")
	}
}

func TestSparkleUsesStaleFeedWhenServerUnreachable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "sparkle_appcast.xml"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	}))
	feedURL := srv.URL + "/appcast.xml"

	client := cache.New(t.TempDir(), 2*time.Second)
	client.TTL = 0
	p := NewSparkleProvider(client)
	app := appscan.AppBundle{Name: "Fixture", BundleID: "com.example.fixture", ShortVersion: "2.0.0", BuildVersion: "200", SUFeedURL: feedURL}
	opts := Options{MacOSVersion: "15.4", Arch: "arm64"}

	fresh := p.checkOne(context.Background(), app, opts)
	if fresh.Status != model.StatusOutdated {
		t.Fatalf("fresh check: status=%s err=%q", fresh.Status, fresh.Error)
	}

	srv.Close()
	stale := p.checkOne(context.Background(), app, opts)
	if stale.Status != model.StatusOutdated || stale.Error != "" || stale.LatestVersion != fresh.LatestVersion {
		t.Fatalf("unreachable server must reuse the cached feed: %+v", stale)
	}
	if !strings.Contains(stale.Note, "server unreachable") {
		t.Fatalf("stale result must say so in its note, got %q", stale.Note)
	}
}
