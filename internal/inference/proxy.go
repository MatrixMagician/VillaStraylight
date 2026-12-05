package inference

import (
	"fmt"
	"net/http"
	"slices"
)

// proxy.go is the ONE decision villa-inferproxy makes about a request before
// forwarding it (GHSA-gvp9, ADR-0011): is this method+path pair one of the two
// routes the sandbox may reach? Everything else is refused. It is pure so the
// allowlist is testable without a live proxy or a live llama-server, mirroring
// how internal/websafe keeps its own routing decisions pure and seamed.

// ProxyAllowed reports whether method+path is one of the two routes
// villa-inferproxy forwards to villa-llama: POST /v1/chat/completions and GET
// /v1/models. Every other method+path pair — /slots, /metrics, /props, every
// other /v1 route — is refused. This is a NARROWER allowlist than
// llama-server's whole unauthenticated HTTP surface, never a mirror of it.
func ProxyAllowed(method, path string) bool {
	switch {
	case method == http.MethodPost && path == "/v1/chat/completions":
		return true
	case method == http.MethodGet && path == "/v1/models":
		return true
	default:
		return false
	}
}

// GatewayRow is one routing-table row of villa-gateway (ADR-0049): a catalog model id
// and the container-DNS name of the unit that serves it. The id is bare; the table
// answers to the prefixed spelling as well.
type GatewayRow struct {
	ID       string
	Upstream string
}

// GatewayTable is villa-gateway's routing table, built once at startup from the rows
// rendered into the unit. It answers each id in two spellings, bare and with the prefix
// `villa code` gives a model (config.ModelIDPrefix), so nothing is stripped at request
// time and a client sees one id per model.
type GatewayTable struct {
	rows   []GatewayRow
	byName map[string]string
}

// NewGatewayTable builds the table. It fails closed on an empty table, an id outside
// [A-Za-z0-9._-] (the ids are rendered as one Exec token), an empty upstream, and any id
// that two rows would answer to, in either spelling.
func NewGatewayTable(prefix string, rows []GatewayRow) (GatewayTable, error) {
	if len(rows) == 0 {
		return GatewayTable{}, fmt.Errorf("inference: gateway table has no rows")
	}
	t := GatewayTable{rows: slices.Clone(rows), byName: make(map[string]string, 2*len(rows))}
	for _, r := range rows {
		if !ValidGatewayID(r.ID) {
			return GatewayTable{}, fmt.Errorf("inference: gateway id %q must match [A-Za-z0-9._-]+", r.ID)
		}
		if r.Upstream == "" {
			return GatewayTable{}, fmt.Errorf("inference: gateway id %q has no upstream", r.ID)
		}
		for _, name := range []string{r.ID, prefix + r.ID} {
			if _, dup := t.byName[name]; dup {
				return GatewayTable{}, fmt.Errorf("inference: gateway id %q is answered by two rows", name)
			}
			t.byName[name] = r.Upstream
		}
	}
	return t, nil
}

// ValidGatewayID reports whether id may be a route key: non-empty and only
// [A-Za-z0-9._-], so it renders as one argv token with no systemd specifier or quoting.
func ValidGatewayID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// IDs lists the configured ids in table order, the body of the 404 and of the model list.
func (t GatewayTable) IDs() []string {
	ids := make([]string, len(t.rows))
	for i, r := range t.rows {
		ids[i] = r.ID
	}
	return ids
}

// GatewayAction is what villa-gateway does with a request.
type GatewayAction int

const (
	// GatewayRefuse is a method+path pair outside ProxyAllowed's two routes: a 403.
	GatewayRefuse GatewayAction = iota
	// GatewayListModels answers the model list from the table, with no upstream call.
	GatewayListModels
	// GatewayForward relays the request to GatewayDecision.Upstream.
	GatewayForward
	// GatewayUnknownModel is the 404: the model is empty or not in the table. There is
	// no fallback to the primary, so a typo cannot answer from another model.
	GatewayUnknownModel
)

// GatewayDecision is the one decision villa-gateway makes about a request.
type GatewayDecision struct {
	Action GatewayAction
	// Upstream is the container-DNS name of the unit to relay to; set only for
	// GatewayForward.
	Upstream string
	// IDs are the configured ids; set for GatewayListModels and GatewayUnknownModel.
	IDs []string
}

// Decide is villa-gateway's pure routing decision. The two-route allowlist comes first
// (ProxyAllowed, the same one villa-inferproxy applies), then the request's `model`:
// the model list is answered from the table, and a chat completion goes to the row its
// model names, exactly.
func (t GatewayTable) Decide(method, path, model string) GatewayDecision {
	if !ProxyAllowed(method, path) {
		return GatewayDecision{Action: GatewayRefuse}
	}
	if method == http.MethodGet {
		return GatewayDecision{Action: GatewayListModels, IDs: t.IDs()}
	}
	if upstream, ok := t.byName[model]; ok {
		return GatewayDecision{Action: GatewayForward, Upstream: upstream}
	}
	return GatewayDecision{Action: GatewayUnknownModel, IDs: t.IDs()}
}
