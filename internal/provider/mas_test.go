package provider

import (
	"context"
	"errors"
	"testing"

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
