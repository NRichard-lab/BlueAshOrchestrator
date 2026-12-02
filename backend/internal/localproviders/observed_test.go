package localproviders

import "testing"

func TestObservationRequiresMatchingDigestAndEndpoint(t *testing.T) {
	dir := t.TempDir()
	endpoint := Endpoint{Name: "lab", BaseURL: "http://127.0.0.1:1234", Kind: KindOllama}
	model := Capabilities{ID: "lab/coder", Digest: "sha256:a", Tools: BoolValue{Value: true, Source: SourceDetected}, Context: IntValue{Value: 8192, Source: SourceDetected}}
	no, yes := false, true
	if err := RecordObservation(dir, endpoint, model, Observation{Tools: &no, Thinking: &yes, Context: 16384, Verified: true}); err != nil {
		t.Fatal(err)
	}
	if got := ResolveCapabilities(dir, endpoint, model, ModelOverride{}); !got.Verified || got.Tools != (BoolValue{false, SourceObserved}) || got.Thinking != (BoolValue{true, SourceObserved}) || got.Context != (IntValue{16384, SourceObserved}) {
		t.Fatalf("observed model = %+v", got)
	}
	if err := RecordObservation(dir, endpoint, model, Observation{Thinking: &no}); err != nil {
		t.Fatal(err)
	}
	if got := ResolveCapabilities(dir, endpoint, model, ModelOverride{Tools: &yes}); !got.Verified || got.Tools != (BoolValue{true, SourceOverride}) || got.Thinking != (BoolValue{false, SourceObserved}) {
		t.Fatalf("observed model with override = %+v", got)
	}
	for _, digest := range []string{"sha256:b", ""} {
		changed := model
		changed.Digest = digest
		if got := ResolveCapabilities(dir, endpoint, changed, ModelOverride{}); got.Verified || got.Tools != model.Tools || got.Context != model.Context {
			t.Fatalf("observation survived digest change: %+v", got)
		}
	}
	endpoint.BaseURL = "http://127.0.0.1:2345"
	if got := ResolveCapabilities(dir, endpoint, model, ModelOverride{}); got.Verified || got.Tools != model.Tools {
		t.Fatalf("observation survived endpoint change: %+v", got)
	}
}
