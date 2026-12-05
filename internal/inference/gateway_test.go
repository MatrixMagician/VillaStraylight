package inference

import (
	"reflect"
	"testing"
)

func gatewayTestTable(t *testing.T) GatewayTable {
	t.Helper()
	table, err := NewGatewayTable("villa-", []GatewayRow{
		{ID: "qwen3.6-35b-a3b", Upstream: "villa-llama"},
		{ID: "gemma-3-12b", Upstream: "villa-llama-gemma-3-12b"},
	})
	if err != nil {
		t.Fatalf("NewGatewayTable: %v", err)
	}
	return table
}

// TestGatewayDecideRoutesByModel guards ADR-0049's route decision: a known id,
// bare or villa- prefixed, returns its upstream, and nothing is stripped or guessed
// at request time.
func TestGatewayDecideRoutesByModel(t *testing.T) {
	table := gatewayTestTable(t)
	for _, tc := range []struct {
		model, upstream string
	}{
		{"qwen3.6-35b-a3b", "villa-llama"},
		{"villa-qwen3.6-35b-a3b", "villa-llama"},
		{"gemma-3-12b", "villa-llama-gemma-3-12b"},
		{"villa-gemma-3-12b", "villa-llama-gemma-3-12b"},
	} {
		got := table.Decide("POST", "/v1/chat/completions", tc.model)
		if got.Action != GatewayForward || got.Upstream != tc.upstream {
			t.Errorf("Decide(%q) = %+v, want forward to %q", tc.model, got, tc.upstream)
		}
	}
}

// TestGatewayDecideRefusesWhatItCannotRoute: an unknown id and an empty model are
// the 404 that lists the configured ids, never a fallback to the primary, and a
// prefix on its own or a doubled prefix is not an id.
func TestGatewayDecideRefusesWhatItCannotRoute(t *testing.T) {
	table := gatewayTestTable(t)
	wantIDs := []string{"qwen3.6-35b-a3b", "gemma-3-12b"}
	for _, model := range []string{"", "nope", "villa-", "villa-villa-gemma-3-12b", "Gemma-3-12b", "gemma-3-12b "} {
		got := table.Decide("POST", "/v1/chat/completions", model)
		if got.Action != GatewayUnknownModel || got.Upstream != "" || !reflect.DeepEqual(got.IDs, wantIDs) {
			t.Errorf("Decide(%q) = %+v, want unknown-model listing %v and no upstream", model, got, wantIDs)
		}
	}
}

// TestGatewayDecideAnswersModelsFromTheTable: GET the model list is answered from the
// table with no upstream, and the model field is ignored on it.
func TestGatewayDecideAnswersModelsFromTheTable(t *testing.T) {
	got := gatewayTestTable(t).Decide("GET", "/v1/models", "")
	if got.Action != GatewayListModels || got.Upstream != "" || !reflect.DeepEqual(got.IDs, []string{"qwen3.6-35b-a3b", "gemma-3-12b"}) {
		t.Errorf("Decide(GET models) = %+v", got)
	}
}

// TestGatewayDecideKeepsTheTwoRouteAllowlist: any pair ProxyAllowed refuses is refused
// before the model is read, so a known id cannot open another route.
func TestGatewayDecideKeepsTheTwoRouteAllowlist(t *testing.T) {
	table := gatewayTestTable(t)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/slots"}, {"GET", "/metrics"}, {"GET", "/props"}, {"POST", "/v1/embeddings"},
		{"GET", "/v1/chat/completions"}, {"POST", "/v1/models"}, {"", ""},
	} {
		got := table.Decide(tc.method, tc.path, "qwen3.6-35b-a3b")
		if got.Action != GatewayRefuse || got.Upstream != "" {
			t.Errorf("Decide(%q, %q) = %+v, want refuse", tc.method, tc.path, got)
		}
	}
}

// TestNewGatewayTableRefusesWhatIsAmbiguous: a table with no rows, a repeated id, an
// empty upstream or an id outside [A-Za-z0-9._-] is refused at build, because the ids
// are rendered into an Exec line and a route key must name exactly one upstream.
func TestNewGatewayTableRefusesWhatIsAmbiguous(t *testing.T) {
	for name, rows := range map[string][]GatewayRow{
		"empty":           nil,
		"duplicate id":    {{ID: "a", Upstream: "u1"}, {ID: "a", Upstream: "u2"}},
		"id spells other": {{ID: "villa-a", Upstream: "u1"}, {ID: "a", Upstream: "u2"}},
		"no upstream":     {{ID: "a"}},
		"space in id":     {{ID: "a b", Upstream: "u"}},
		"slash in id":     {{ID: "a/b", Upstream: "u"}},
		"percent in id":   {{ID: "a%h", Upstream: "u"}},
		"empty id":        {{ID: "", Upstream: "u"}},
	} {
		if _, err := NewGatewayTable("villa-", rows); err == nil {
			t.Errorf("%s: NewGatewayTable accepted %+v", name, rows)
		}
	}
}
