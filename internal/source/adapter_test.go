package source

import (
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/model"
)

type stubAdapter struct {
	agent string
	refs  []model.SessionRef
}

func (s stubAdapter) Agent() string { return s.agent }
func (s stubAdapter) Discover(root string, excluded map[string]bool) DiscoverResult {
	out := DiscoverResult{}
	for _, r := range s.refs {
		rr := r
		if rr.Agent == "" {
			rr.Agent = s.agent
		}
		rr.SourcePath = root + "/" + rr.SourceID + ".jsonl"
		out.Refs = append(out.Refs, rr)
	}
	return out
}
func (s stubAdapter) ReadStable(ref model.SessionRef) (model.RawSession, error) {
	return model.RawSession{Ref: ref, Messages: []model.Message{{ID: "m1", Role: "user", Text: "hi", Time: time.Now()}}}, nil
}

func TestRegistryDiscoversExtraSourcesAndReportsUnknown(t *testing.T) {
	reg := DefaultRegistry()
	if err := reg.Register(stubAdapter{agent: "custom", refs: []model.SessionRef{{
		SourceID: "c1", SourceKind: model.KindMain, Title: "Custom", CreatedAt: time.Now(), Cwd: "/tmp/p",
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(stubAdapter{agent: "custom"}); err == nil {
		t.Fatal("duplicate adapter registration should fail")
	}
	inv := reg.DiscoverInventory(ScanOptions{
		PiRoot: "/tmp/empty-pi",
		ExtraRoots: []ExtraRoot{
			{Agent: "custom", Root: "/tmp/custom"},
			{Agent: "unverified-agent", Root: "/tmp/unknown"},
		},
	})
	if len(inv.Extra) != 1 || inv.Extra[0].Agent != "custom" || inv.Extra[0].SourceID != "c1" {
		t.Fatalf("extra source not dispatched: %+v", inv.Extra)
	}
	foundIssue := false
	for _, iss := range inv.Issues {
		if iss.Agent == "unverified-agent" && strings.Contains(iss.Error, "unsupported source adapter") {
			foundIssue = true
		}
	}
	if !foundIssue {
		t.Fatalf("unknown adapter should report non-blocking issue: %+v", inv.Issues)
	}
	if len(reg.Supported()) != 3 {
		t.Fatalf("supported adapters=%v", reg.Supported())
	}
}

func TestRegistryCustomAdapterReadStable(t *testing.T) {
	reg := NewRegistry()
	_ = reg.Register(stubAdapter{agent: "custom", refs: []model.SessionRef{{SourceID: "c1"}}})
	ad, ok := reg.Adapter("CUSTOM")
	if !ok {
		t.Fatal("adapter lookup should normalize case")
	}
	raw, err := ad.ReadStable(model.SessionRef{Agent: "custom", SourceID: "c1"})
	if err != nil || len(raw.Messages) != 1 {
		t.Fatalf("ReadStable: %+v err=%v", raw, err)
	}
}
