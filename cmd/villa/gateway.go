package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
)

// gateway.go is the thin cobra caller for the HIDDEN `villa gateway-serve` subcommand:
// the container entrypoint of the villa-gateway Quadlet unit (#462, ADR-0049). It is the
// one loopback /v1 endpoint for a client that is not Open WebUI: it routes by the request's
// `model` to the primary or a resident slot, takes its OWN bearer (never the inference
// key), and injects the real LLAMA_API_KEY on the upstream leg.
//
// It shares villa-inferproxy's shape and its two-route allowlist (inference.ProxyAllowed,
// reached through GatewayTable.Decide, the one pure decision) and none of its trust zone:
// the proxy's inbound leg takes no credential because only a task VM can dial it
// (ADR-0011), and this one is published on a host loopback port, so every request needs
// the bearer. It relays; it originates no request, which is why it holds the ADR-0014
// gate entry the proxy holds.

// gatewayMaxBodyBytes bounds one request body. Unlike the proxy, the gateway reads the
// body to find `model`, so the cap is enforced on that read.
const gatewayMaxBodyBytes = 4 << 20

// Deadlines for the container-internal socket, the inferproxy's reasoning: bound the
// slowloris window and an idle keep-alive, and set NO WriteTimeout, because a streamed
// completion can legitimately run long.
const (
	gatewayReadHeaderTimeout = 30 * time.Second
	gatewayIdleTimeout       = 120 * time.Second
)

// gatewayUnitPattern is the shape of an upstream unit name that may be dialled: a
// container-DNS name. A route is rendered by villa, but the flag is the process's only
// input, so it is checked rather than trusted.
var gatewayUnitPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// gatewayDeps are the injectable seams runGateway drives.
type gatewayDeps struct {
	// GatewayKey is the gateway's own bearer (VILLA_GATEWAY_KEY); every request must carry it.
	GatewayKey string
	// APIKey is the real LLAMA_API_KEY, injected on the upstream leg only.
	APIKey string
	// Root composes a unit's in-network base URL from its container-DNS name.
	Root func(unit string) *url.URL
	// MaxBodyBytes bounds a request body (see gatewayMaxBodyBytes).
	MaxBodyBytes int64
	// Transport is the outbound RoundTripper; nil selects the default.
	Transport http.RoundTripper
	// Serve binds addr and serves h until it errors; stubbed in tests.
	Serve func(ctx context.Context, addr string, h http.Handler) error
}

// newGateway builds the HIDDEN `villa gateway-serve` subcommand: not a user verb, it
// runs only inside the villa-gateway container.
func newGateway() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "gateway-serve",
		Hidden: true,
		Short:  "Serve the model-routing /v1 gateway (internal; runs inside the villa-gateway container)",
		Long: "Serve the VillaStraylight gateway (ADR-0049): routes POST /v1/chat/completions by the request's " +
			"model to the primary or a resident slot and answers GET /v1/models from its table, behind its own " +
			"bearer, injecting the real LLAMA_API_KEY upstream. An INTERNAL container entrypoint; the unit " +
			"publishes one loopback port. Not a user-facing command.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			os.Exit(runGateway(cmd, args, liveGatewayDeps()))
			return nil
		},
	}
	cmd.Flags().String("host", "0.0.0.0", "container-internal bind host (the unit publishes one loopback port)")
	cmd.Flags().Int("port", config.GatewayContainerPort, "container-internal listen port")
	cmd.Flags().StringArray("route", nil, "one routing-table row, id=unit (repeatable; rendered from config.toml)")
	return cmd
}

// runGateway builds the table from the --route rows, refuses what cannot serve, and
// serves. It RETURNS the exit code so gateway_test.go drives it with a stubbed Serve.
func runGateway(cmd *cobra.Command, _ []string, d *gatewayDeps) int {
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	fail := func(format string, args ...any) int {
		fmt.Fprintf(errOut, "gateway: "+format+"\n", args...)
		return exitBlocked
	}

	host, err := cmd.Flags().GetString("host")
	if err != nil {
		return fail("%v", err)
	}
	port, err := cmd.Flags().GetInt("port")
	if err != nil {
		return fail("%v", err)
	}
	routes, err := cmd.Flags().GetStringArray("route")
	if err != nil {
		return fail("%v", err)
	}

	// Fail closed on an empty bearer of either kind, as the proxy does for its one: a
	// gateway with no gateway key would take every request or none, and one with no
	// upstream key can only relay 401s.
	if d.GatewayKey == "" || d.APIKey == "" {
		return fail("refusing to serve with an empty bearer (%s or %s unset); the villa-gateway unit's 0600 "+
			"EnvironmentFile entries must supply both — re-run `villa install --gateway` to regenerate",
			orchestrate.GatewayKeyEnv, orchestrate.UpstreamKeyEnv)
	}
	if len(routes) == 0 {
		return fail("no --route given; the unit renders one per served and resident model")
	}
	rows := make([]inference.GatewayRow, 0, len(routes))
	for _, r := range routes {
		id, unit, ok := strings.Cut(r, "=")
		if !ok {
			return fail("route %q is not id=unit", r)
		}
		if !inference.ValidGatewayID(id) {
			return fail("route %q: id %q must match [A-Za-z0-9._-]+", r, id)
		}
		if !gatewayUnitPattern.MatchString(unit) {
			return fail("route %q: unit %q is not a container-DNS name", r, unit)
		}
		rows = append(rows, inference.GatewayRow{ID: id, Upstream: unit})
	}
	table, err := inference.NewGatewayTable(config.ModelIDPrefix, rows)
	if err != nil {
		return fail("%v", err)
	}

	handler := buildGatewayHandler(table, d.Root, d.GatewayKey, d.APIKey, d.MaxBodyBytes, d.Transport)
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	fmt.Fprintf(out, "villa gateway-serve listening on http://%s (container-internal), %d model(s)\n", addr, len(rows))
	if err := d.Serve(cmdContext(cmd), addr, handler); err != nil {
		return fail("serve: %v", err)
	}
	return exitPass
}

// gatewayLog is the gateway process's own log (stderr, so the unit's journal): what a
// client must not be told, such as a transport error, lands here instead.
var gatewayLog = log.New(os.Stderr, "villa-gateway: ", log.LstdFlags)

// buildGatewayHandler wires the one pure decision to an httputil.ReverseProxy. Order is
// load-bearing: the bearer first, so an unauthenticated probe learns nothing about which
// routes exist; the allowlist second; then the body is read, capped, and its model decides
// the upstream. The inbound bearer is replaced, never forwarded.
func buildGatewayHandler(table inference.GatewayTable, root func(string) *url.URL, gatewayKey, apiKey string, maxBodyBytes int64, transport http.RoundTripper) http.Handler {
	want := []byte("Bearer " + gatewayKey)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "gateway: a bearer is required", http.StatusUnauthorized)
			return
		}
		// The method and path alone settle a refusal and the model list; the body is
		// read only for the one route that needs its model.
		switch first := table.Decide(r.Method, r.URL.Path, ""); first.Action {
		case inference.GatewayRefuse:
			http.Error(w, "gateway: refused — not on the /v1 allowlist", http.StatusForbidden)
			return
		case inference.GatewayListModels:
			writeGatewayModels(w, first.IDs)
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "gateway: request body exceeds the size cap", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "gateway: could not read the request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req) // not JSON, or a non-string model, is "no model": the 404 below

		d := table.Decide(r.Method, r.URL.Path, req.Model)
		if d.Action != inference.GatewayForward {
			writeGatewayUnknownModel(w, req.Model, d.IDs)
			return
		}
		upstream := root(d.Upstream)
		rp := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(upstream)
				pr.Out.Header.Set("Authorization", "Bearer "+apiKey)
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				// The transport error names the upstream's DNS name and the resolver, so it
				// goes to the process's own log and the client is told only which model.
				gatewayLog.Printf("upstream %s for model %q: %v", d.Upstream, req.Model, err)
				http.Error(w, fmt.Sprintf("gateway: the unit serving %q is not answering", req.Model), http.StatusBadGateway)
			},
		}
		if transport != nil {
			rp.Transport = transport
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		rp.ServeHTTP(w, r)
	})
}

// writeGatewayModels answers the model list in OpenAI's shape: the bare ids, one per model.
func writeGatewayModels(w http.ResponseWriter, ids []string) {
	type entry struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	list := struct {
		Object string  `json:"object"`
		Data   []entry `json:"data"`
	}{Object: "list", Data: make([]entry, len(ids))}
	for i, id := range ids {
		list.Data[i] = entry{ID: id, Object: "model", OwnedBy: "villa"}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}

// writeGatewayUnknownModel is the 404: an OpenAI-shaped error that names the configured
// ids, so a typo is fixed from the response alone.
func writeGatewayUnknownModel(w http.ResponseWriter, model string, ids []string) {
	msg := fmt.Sprintf("the model %q is not served here; configured models: %s", model, strings.Join(ids, ", "))
	if model == "" {
		msg = "the request names no model; configured models: " + strings.Join(ids, ", ")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"message": msg, "type": "invalid_request_error", "code": "model_not_found", "models": ids,
	}})
}

// liveGatewayDeps wires gatewayDeps to the container runtime: both bearers from the
// environment the two 0600 EnvironmentFile= entries supply, the upstream root from the
// orchestrate seam, and websafe.go's shared shutdown helper.
func liveGatewayDeps() *gatewayDeps {
	return &gatewayDeps{
		GatewayKey: os.Getenv(orchestrate.GatewayKeyEnv),
		APIKey:     os.Getenv(orchestrate.UpstreamKeyEnv),
		Root: func(unit string) *url.URL {
			u, _ := url.Parse(orchestrate.GatewayUpstreamRoot(unit)) // unit passed gatewayUnitPattern
			return u
		},
		MaxBodyBytes: gatewayMaxBodyBytes,
		Serve: func(ctx context.Context, addr string, h http.Handler) error {
			return serveUntilCancelled(ctx, gatewayHTTPServer(addr, h))
		},
	}
}

// gatewayHTTPServer builds the configured http.Server, separate from the Serve closure so
// a test asserts the deadlines on the production server without binding a socket.
func gatewayHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: gatewayReadHeaderTimeout,
		IdleTimeout:       gatewayIdleTimeout,
	}
}
