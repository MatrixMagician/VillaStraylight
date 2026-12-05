package orchestrate

// gateway.go holds villa-gateway's managed-service constants, view builder and 0600 env
// file (#462, ADR-0049): the one loopback /v1 endpoint that routes by the request's
// model field to the primary and every resident slot. It runs the villa binary in the
// distroless base villa-websafe already pins, so it adds no image literal, no pin row and
// no seam-gate surface, and it joins villa-closed.network and nothing else.

import (
	"fmt"

	"github.com/MatrixMagician/VillaStraylight/internal/inference"
)

const (
	// GatewayKeyEnv is the environment variable `villa gateway-serve` reads its own
	// bearer from, supplied by the gateway's 0600 EnvironmentFile=. The command tier
	// reads it from here, so the env file and the reader cannot drift.
	GatewayKeyEnv = "VILLA_GATEWAY_KEY"

	// UpstreamKeyEnv is the variable the inference unit's own 0600 env file carries
	// the real api key in; the gateway reads it for the leg it injects it on.
	UpstreamKeyEnv = "LLAMA_API_KEY"
)

// GatewayUpstreamRoot returns the in-network base URL of one llama-server unit, named
// by its container-DNS name, WITHOUT the /v1 suffix: the gateway forwards the inbound
// path, which already carries it (the LlamaInNetworkRoot reasoning). Every unit shares
// the inference seam's container-internal port, so the port is composed here from the
// seam and never typed in the command tier.
func GatewayUpstreamRoot(unit string) string {
	return fmt.Sprintf("http://%s:%d", unit, inference.ServerPort())
}
