package provider

import (
	"os"
	"path/filepath"
	"testing"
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
