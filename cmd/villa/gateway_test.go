package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/inference"
)

// gateway_test.go drives the hidden `villa gateway-serve` handler off-network
// (ADR-0049): a fake upstream per unit stands in for villa-llama and each resident
// slot, and no listener is bound except where a real server is the thing under test.

// gatewayUpstream is an httptest server standing in for one llama-server unit. It
// records the last request it served.
type gatewayUpstream struct {
	srv    *httptest.Server
	method string
	path   string
	auth   string
	body   string
	hits   int
}

func newGatewayUpstream(t *testing.T, name string) *gatewayUpstream {
	t.Helper()
	u := &gatewayUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.hits++
		u.method, u.path, u.auth, u.body = r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)
		_, _ = w.Write([]byte(`{"from":"` + name + `"}`))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// gatewayTestHandler builds the handler over two fake units, "primary" for
// qwen3.6-35b-a3b and "slot" for gemma-3-12b.
func gatewayTestHandler(t *testing.T, maxBody int64) (h http.Handler, primary, slot *gatewayUpstream) {
	t.Helper()
	primary, slot = newGatewayUpstream(t, "primary"), newGatewayUpstream(t, "slot")
	table, err := inference.NewGatewayTable("villa-", []inference.GatewayRow{
		{ID: "qwen3.6-35b-a3b", Upstream: "villa-llama"},
		{ID: "gemma-3-12b", Upstream: "villa-llama-gemma-3-12b"},
	})
	if err != nil {
		t.Fatalf("NewGatewayTable: %v", err)
	}
	roots := map[string]string{"villa-llama": primary.srv.URL, "villa-llama-gemma-3-12b": slot.srv.URL}
	h = buildGatewayHandler(table, func(upstream string) *url.URL {
		u, _ := url.Parse(roots[upstream])
		return u
	}, "gateway-key", "llama-key", maxBody, nil)
	return h, primary, slot
}

func gatewayDo(h http.Handler, method, path, bearer, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestGatewayForwardsByModelWithTheRealKey: each model id reaches its own unit, the
// upstream sees the inference key and never the inbound gateway bearer, and the body
// is forwarded unchanged.
func TestGatewayForwardsByModelWithTheRealKey(t *testing.T) {
	h, primary, slot := gatewayTestHandler(t, gatewayMaxBodyBytes)
	for _, tc := range []struct {
		model string
		want  *gatewayUpstream
		other *gatewayUpstream
	}{
		{"qwen3.6-35b-a3b", primary, slot},
		{"villa-qwen3.6-35b-a3b", primary, slot},
		{"gemma-3-12b", slot, primary},
		{"villa-gemma-3-12b", slot, primary},
	} {
		tc.want.hits, tc.other.hits = 0, 0
		body := `{"model":"` + tc.model + `","messages":[]}`
		rec := gatewayDo(h, http.MethodPost, "/v1/chat/completions", "gateway-key", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, body %s", tc.model, rec.Code, rec.Body.String())
		}
		if tc.want.hits != 1 || tc.other.hits != 0 {
			t.Errorf("%s: hits want=%d other=%d, want 1 and 0", tc.model, tc.want.hits, tc.other.hits)
		}
		if tc.want.auth != "Bearer llama-key" {
			t.Errorf("%s: upstream Authorization = %q, want the injected inference key", tc.model, tc.want.auth)
		}
		if strings.Contains(tc.want.auth, "gateway-key") {
			t.Errorf("%s: the inbound gateway bearer reached the upstream", tc.model)
		}
		if tc.want.method != http.MethodPost || tc.want.path != "/v1/chat/completions" || tc.want.body != body {
			t.Errorf("%s: upstream saw %s %s %q", tc.model, tc.want.method, tc.want.path, tc.want.body)
		}
	}
}

// TestGatewayRequiresItsOwnBearer: a missing, wrong or inference-key bearer is a 401
// before anything else is decided, so an unauthenticated probe learns nothing about
// the routes, and no upstream is reached.
func TestGatewayRequiresItsOwnBearer(t *testing.T) {
	h, primary, slot := gatewayTestHandler(t, gatewayMaxBodyBytes)
	for _, tc := range []struct{ name, method, path, bearer string }{
		{"missing", http.MethodPost, "/v1/chat/completions", ""},
		{"wrong", http.MethodPost, "/v1/chat/completions", "nope"},
		{"inference key", http.MethodPost, "/v1/chat/completions", "llama-key"},
		{"models, missing", http.MethodGet, "/v1/models", ""},
		{"refused route, missing", http.MethodGet, "/slots", ""},
		{"root", http.MethodGet, "/", ""},
	} {
		rec := gatewayDo(h, tc.method, tc.path, tc.bearer, `{"model":"gemma-3-12b"}`)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", tc.name, rec.Code)
		}
	}
	if primary.hits+slot.hits != 0 {
		t.Errorf("an unauthenticated request reached an upstream (%d, %d)", primary.hits, slot.hits)
	}
}

// TestGatewayRefusesRoutesOutsideTheAllowlist: with the right bearer, every route but
// the two is a 403 before an upstream is reached, including the ones that fingerprint
// the host.
func TestGatewayRefusesRoutesOutsideTheAllowlist(t *testing.T) {
	h, primary, slot := gatewayTestHandler(t, gatewayMaxBodyBytes)
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/slots"}, {http.MethodGet, "/metrics"}, {http.MethodGet, "/props"},
		{http.MethodPost, "/v1/embeddings"}, {http.MethodGet, "/v1/chat/completions"},
	} {
		if rec := gatewayDo(h, route.method, route.path, "gateway-key", `{"model":"gemma-3-12b"}`); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s status = %d, want 403", route.method, route.path, rec.Code)
		}
	}
	if primary.hits+slot.hits != 0 {
		t.Errorf("a refused route reached an upstream (%d, %d)", primary.hits, slot.hits)
	}
}

// TestGatewayUnknownModelIs404ListingTheIds: an unknown id, an empty model, a missing
// model and a body that is not JSON are all the 404 that names the configured ids, and
// none of them falls back to the primary.
func TestGatewayUnknownModelIs404ListingTheIds(t *testing.T) {
	h, primary, slot := gatewayTestHandler(t, gatewayMaxBodyBytes)
	for _, body := range []string{`{"model":"nope"}`, `{"model":""}`, `{"messages":[]}`, `not json`, `{"model":5}`, ``} {
		rec := gatewayDo(h, http.MethodPost, "/v1/chat/completions", "gateway-key", body)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%q: status = %d, want 404", body, rec.Code)
		}
		for _, id := range []string{"qwen3.6-35b-a3b", "gemma-3-12b"} {
			if !strings.Contains(rec.Body.String(), id) {
				t.Errorf("%q: 404 body does not list %q: %s", body, id, rec.Body.String())
			}
		}
	}
	if primary.hits+slot.hits != 0 {
		t.Errorf("an unroutable request reached an upstream (%d, %d)", primary.hits, slot.hits)
	}
}

// TestGatewayAnswersTheModelListFromTheTable: GET the model list is local, an OpenAI
// list of the bare ids in table order, and reaches no upstream.
func TestGatewayAnswersTheModelListFromTheTable(t *testing.T) {
	h, primary, slot := gatewayTestHandler(t, gatewayMaxBodyBytes)
	rec := gatewayDo(h, http.MethodGet, "/v1/models", "gateway-key", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Object string `json:"object"`
		Data   []struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("model list is not JSON: %v\n%s", err, rec.Body.String())
	}
	if got.Object != "list" || len(got.Data) != 2 || got.Data[0].ID != "qwen3.6-35b-a3b" || got.Data[1].ID != "gemma-3-12b" || got.Data[0].Object != "model" {
		t.Errorf("model list = %+v", got)
	}
	if primary.hits+slot.hits != 0 {
		t.Errorf("the model list reached an upstream (%d, %d)", primary.hits, slot.hits)
	}
}

// TestGatewayCapsRequestBody: a body over the cap is a 413, read before the model is
// parsed and never forwarded. The gateway has to read the body to route it, so the cap
// is enforced on that read.
func TestGatewayCapsRequestBody(t *testing.T) {
	h, primary, slot := gatewayTestHandler(t, 16)
	rec := gatewayDo(h, http.MethodPost, "/v1/chat/completions", "gateway-key", `{"model":"gemma-3-12b","padding":"far too long a body for the cap"}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", rec.Code)
	}
	if primary.hits+slot.hits != 0 {
		t.Errorf("an oversized body reached an upstream (%d, %d)", primary.hits, slot.hits)
	}
}

// TestGatewayStopsASlotThatIsDownWith502: a configured id whose unit is stopped is a
// 502, not a 404, because the table says what is configured and not what is running.
func TestGatewayStopsASlotThatIsDownWith502(t *testing.T) {
	h, _, slot := gatewayTestHandler(t, gatewayMaxBodyBytes)
	slot.srv.Close()
	rec := gatewayDo(h, http.MethodPost, "/v1/chat/completions", "gateway-key", `{"model":"gemma-3-12b"}`)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
}

// TestGatewayBadGatewayBodyHidesTheUpstream: the 502 a client with the bearer reads names
// the model it asked for and says its unit is not answering, and nothing of the transport
// error (the upstream's DNS name, the resolver address); the error goes to the process's
// own log instead.
func TestGatewayBadGatewayBodyHidesTheUpstream(t *testing.T) {
	var logged bytes.Buffer
	prev := gatewayLog
	gatewayLog = log.New(&logged, "", 0)
	t.Cleanup(func() { gatewayLog = prev })

	h, _, slot := gatewayTestHandler(t, gatewayMaxBodyBytes)
	addr := strings.TrimPrefix(slot.srv.URL, "http://")
	slot.srv.Close()
	rec := gatewayDo(h, http.MethodPost, "/v1/chat/completions", "gateway-key", `{"model":"gemma-3-12b"}`)
	body := rec.Body.String()
	if rec.Code != http.StatusBadGateway || !strings.Contains(body, "gemma-3-12b") || !strings.Contains(body, "not answering") {
		t.Errorf("502 body = %d %q, want the model id and that its unit is not answering", rec.Code, body)
	}
	for _, leak := range []string{addr, "dial", "connect", "villa-llama", "lookup"} {
		if strings.Contains(body, leak) {
			t.Errorf("502 body %q leaks %q", body, leak)
		}
	}
	if !strings.Contains(logged.String(), addr) {
		t.Errorf("the underlying error was not logged: %q", logged.String())
	}
}

func gatewayTestCmd() (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("host", "0.0.0.0", "")
	cmd.Flags().Int("port", 0, "")
	cmd.Flags().StringArray("route", nil, "")
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	return cmd, &out, &errOut
}

// TestRunGatewayServesTheRenderedTable: the --route tokens the unit renders become the
// table, the listen address is the container-internal one, and the handler serves.
func TestRunGatewayServesTheRenderedTable(t *testing.T) {
	cmd, out, _ := gatewayTestCmd()
	_ = cmd.Flags().Set("port", "8094")
	_ = cmd.Flags().Set("route", "qwen3.6-35b-a3b=villa-llama")
	_ = cmd.Flags().Set("route", "gemma-3-12b=villa-llama-gemma-3-12b")
	var handler http.Handler
	d := &gatewayDeps{
		GatewayKey: "gateway-key", APIKey: "llama-key", MaxBodyBytes: gatewayMaxBodyBytes,
		Root: func(string) *url.URL { u, _ := url.Parse("http://127.0.0.1:1"); return u },
		Serve: func(_ context.Context, addr string, h http.Handler) error {
			handler = h
			if addr != "0.0.0.0:8094" {
				t.Errorf("serve addr = %q", addr)
			}
			return nil
		},
	}
	if code := runGateway(cmd, nil, d); code != exitPass {
		t.Fatalf("runGateway = %d, want exitPass; out=%s", code, out.String())
	}
	rec := gatewayDo(handler, http.MethodGet, "/v1/models", "gateway-key", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "gemma-3-12b") {
		t.Errorf("served handler: %d %s", rec.Code, rec.Body.String())
	}
}

// TestRunGatewayRefusesWhatCannotServe: an empty bearer of either kind, no route, a
// malformed route and a repeated id are all refused before the socket is bound,
// because a gateway that can only answer 401s or 502s is a worse failure than none.
func TestRunGatewayRefusesWhatCannotServe(t *testing.T) {
	for name, tc := range map[string]struct {
		gwKey, apiKey string
		routes        []string
		want          string
	}{
		"no gateway bearer": {"", "k", []string{"a=villa-llama"}, "empty bearer"},
		"no inference key":  {"g", "", []string{"a=villa-llama"}, "empty bearer"},
		"no routes":         {"g", "k", nil, "no --route"},
		"no equals":         {"g", "k", []string{"a"}, "id=unit"},
		"bad id":            {"g", "k", []string{"a b=villa-llama"}, "id"},
		"bad unit":          {"g", "k", []string{"a=../etc"}, "unit"},
		"duplicate id":      {"g", "k", []string{"a=villa-llama", "a=villa-llama-x"}, "two rows"},
	} {
		cmd, _, errOut := gatewayTestCmd()
		for _, r := range tc.routes {
			_ = cmd.Flags().Set("route", r)
		}
		served := false
		d := &gatewayDeps{
			GatewayKey: tc.gwKey, APIKey: tc.apiKey, MaxBodyBytes: gatewayMaxBodyBytes,
			Root:  func(string) *url.URL { u, _ := url.Parse("http://127.0.0.1:1"); return u },
			Serve: func(context.Context, string, http.Handler) error { served = true; return nil },
		}
		if code := runGateway(cmd, nil, d); code != exitBlocked {
			t.Errorf("%s: runGateway = %d, want exitBlocked", name, code)
		}
		if served {
			t.Errorf("%s: bound the listener", name)
		}
		if !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("%s: stderr missing %q:\n%s", name, tc.want, errOut.String())
		}
	}
}

// TestRunGatewayServeError: a bind failure is exitBlocked.
func TestRunGatewayServeError(t *testing.T) {
	cmd, _, errOut := gatewayTestCmd()
	_ = cmd.Flags().Set("route", "a=villa-llama")
	d := &gatewayDeps{
		GatewayKey: "g", APIKey: "k", MaxBodyBytes: gatewayMaxBodyBytes,
		Root:  func(string) *url.URL { u, _ := url.Parse("http://127.0.0.1:1"); return u },
		Serve: func(context.Context, string, http.Handler) error { return errors.New("bind: address in use") },
	}
	if code := runGateway(cmd, nil, d); code != exitBlocked || !strings.Contains(errOut.String(), "address in use") {
		t.Fatalf("runGateway = %d, stderr %s", code, errOut.String())
	}
}

// TestGatewayCommandIsHidden: `villa gateway-serve` is an internal container
// entrypoint, and its production server carries the read and idle deadlines and no
// write deadline (a streamed completion must not be cut off).
func TestGatewayCommandIsHidden(t *testing.T) {
	cmd := newGateway()
	if cmd.Use != "gateway-serve" || !cmd.Hidden {
		t.Fatalf("Use=%q Hidden=%v, want hidden gateway-serve", cmd.Use, cmd.Hidden)
	}
	srv := gatewayHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout != gatewayReadHeaderTimeout || srv.IdleTimeout != gatewayIdleTimeout || srv.WriteTimeout != 0 {
		t.Errorf("deadlines: %v %v write %v", srv.ReadHeaderTimeout, srv.IdleTimeout, srv.WriteTimeout)
	}
}
