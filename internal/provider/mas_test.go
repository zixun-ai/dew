package provider

import (
	"context"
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
