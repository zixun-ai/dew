package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"dew/internal/appscan"
	"dew/internal/execx"
	"dew/internal/model"
)

func TestParseMASOutput(t *testing.T) {
	listRaw := []byte("409183694  Keynote    (14.4)\n640199958  Developer  (11.1.2)\n")
	outdatedRaw := []byte("409183694 Keynote (14.4 -> 14.5)\n")
	apps := []appscan.AppBundle{
		{
			Name:          "Keynote",
			Path:          "/Applications/Keynote.app",
			CanonicalPath: "/Applications/Keynote.app",
			BundleID:      "com.apple.iWork.Keynote",
			HasMASReceipt: true,
			BuildVersion:  "7043.0.93",
		},
	}

	items := ParseMASOutput(listRaw, outdatedRaw, apps)
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}

	byID := make(map[string]model.Item)
	for _, it := range items {
		byID[it.ID] = it
	}

	kn := byID["mas:409183694"]
	if kn.Status != model.StatusOutdated || kn.LatestVersion != "14.5" || kn.BundleID != "com.apple.iWork.Keynote" {
		t.Fatalf("unexpected Keynote item: %+v", kn)
	}
	dev := byID["mas:640199958"]
	if dev.Status != model.StatusUpToDate {
		t.Fatalf("unexpected Developer item: %+v", dev)
	}
}

func TestMASProviderSkipsWhenCLIMissing(t *testing.T) {
	ran := false
	p := &MASProvider{
		LookPathFunc: func(string) (string, bool) { return "", false },
		RunFunc: func(context.Context, execx.Options, string, ...string) (execx.Result, error) {
			ran = true
			return execx.Result{}, nil
		},
	}
	res := p.Check(context.Background(), Options{})
	if res.Available || res.Skipped == "" || ran {
		t.Fatalf("expected clean skip when mas missing: avail=%v skipped=%q ran=%v", res.Available, res.Skipped, ran)
	}
}

func TestMASProviderMarksAppsUnknownWhenOutdatedFails(t *testing.T) {
	p := &MASProvider{
		LookPathFunc: func(string) (string, bool) { return "/opt/homebrew/bin/mas", true },
		RunFunc: func(_ context.Context, _ execx.Options, _ string, args ...string) (execx.Result, error) {
			if args[0] == "list" {
				return execx.Result{Stdout: []byte("682658836  GarageBand  (10.4.12)\n")}, nil
			}
			return execx.Result{ExitCode: 1}, errors.New("exit status 1")
		},
	}
	res := p.Check(context.Background(), Options{})
	if len(res.Items) != 1 {
		t.Fatalf("len(items) = %d, want 1", len(res.Items))
	}
	gb := res.Items[0]
	if gb.Status != model.StatusError || gb.Error == "" || gb.LatestVersion != "" {
		t.Fatalf("a failed 'mas outdated' must not report GarageBand up to date: %+v", gb)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("expected a provider warning for the failed 'mas outdated'")
	}
}

// fakeMAS serves `mas list` from *list and counts `mas outdated` calls.
type fakeMAS struct {
	list          string
	outdated      string
	outdatedFails bool
	outdatedCalls int
}

func (f *fakeMAS) provider(dir string) *MASProvider {
	return &MASProvider{
		CacheDir:     dir,
		LookPathFunc: func(string) (string, bool) { return "/opt/homebrew/bin/mas", true },
		RunFunc: func(_ context.Context, _ execx.Options, _ string, args ...string) (execx.Result, error) {
			if args[0] == "list" {
				return execx.Result{Stdout: []byte(f.list)}, nil
			}
			f.outdatedCalls++
			if f.outdatedFails {
				return execx.Result{ExitCode: 1}, errors.New("exit status 1")
			}
			return execx.Result{Stdout: []byte(f.outdated)}, nil
		},
	}
}

func statusOf(t *testing.T, res Result) model.Status {
	t.Helper()
	if len(res.Items) != 1 {
		t.Fatalf("len(items) = %d, want 1", len(res.Items))
	}
	return res.Items[0].Status
}

func TestMASOutdatedCache(t *testing.T) {
	const list = "682658836  GarageBand  (10.4.12)\n"
	const outdated = "682658836 GarageBand (10.4.12 -> 10.4.15)\n"
	ctx := context.Background()

	t.Run("second run within TTL reuses the cached output", func(t *testing.T) {
		f := &fakeMAS{list: list, outdated: outdated}
		p := f.provider(t.TempDir())
		for range 2 {
			if got := statusOf(t, p.Check(ctx, Options{})); got != model.StatusOutdated {
				t.Fatalf("status = %s, want outdated", got)
			}
		}
		if f.outdatedCalls != 1 {
			t.Fatalf("mas outdated ran %d times, want 1", f.outdatedCalls)
		}
	})

	t.Run("a changed mas list invalidates the cache", func(t *testing.T) {
		f := &fakeMAS{list: list, outdated: outdated}
		p := f.provider(t.TempDir())
		p.Check(ctx, Options{})
		f.list, f.outdated = "682658836  GarageBand  (10.4.15)\n", ""
		if got := statusOf(t, p.Check(ctx, Options{})); got != model.StatusUpToDate {
			t.Fatalf("status after update = %s, want up_to_date", got)
		}
		if f.outdatedCalls != 2 {
			t.Fatalf("mas outdated ran %d times, want 2", f.outdatedCalls)
		}
	})

	t.Run("an expired entry is refetched", func(t *testing.T) {
		f := &fakeMAS{list: list, outdated: outdated}
		p := f.provider(t.TempDir())
		p.Check(ctx, Options{})
		old := time.Now().Add(-masOutdatedTTL - time.Second)
		data, _ := os.ReadFile(p.outdatedCachePath())
		var e masOutdatedEntry
		if err := json.Unmarshal(data, &e); err != nil {
			t.Fatal(err)
		}
		e.FetchedAt = old
		data, _ = json.Marshal(e)
		if err := os.WriteFile(p.outdatedCachePath(), data, 0o644); err != nil {
			t.Fatal(err)
		}
		p.Check(ctx, Options{})
		if f.outdatedCalls != 2 {
			t.Fatalf("mas outdated ran %d times, want 2", f.outdatedCalls)
		}
	})

	t.Run("--no-cache always runs mas outdated", func(t *testing.T) {
		f := &fakeMAS{list: list, outdated: outdated}
		p := f.provider(t.TempDir())
		p.Check(ctx, Options{})
		p.Check(ctx, Options{NoCache: true})
		if f.outdatedCalls != 2 {
			t.Fatalf("mas outdated ran %d times, want 2", f.outdatedCalls)
		}
	})

	t.Run("a failed run is never cached", func(t *testing.T) {
		f := &fakeMAS{list: list, outdated: outdated, outdatedFails: true}
		p := f.provider(t.TempDir())
		if got := statusOf(t, p.Check(ctx, Options{})); got != model.StatusError {
			t.Fatalf("status = %s, want error", got)
		}
		f.outdatedFails = false
		if got := statusOf(t, p.Check(ctx, Options{})); got != model.StatusOutdated {
			t.Fatalf("status after recovery = %s, want outdated", got)
		}
		if f.outdatedCalls != 2 {
			t.Fatalf("mas outdated ran %d times, want 2", f.outdatedCalls)
		}
	})
}
