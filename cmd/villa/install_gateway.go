package main

import (
	"context"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/install"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
	"github.com/MatrixMagician/VillaStraylight/internal/status"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// install_gateway.go is `villa install --gateway`'s liveness wait (#462, ADR-0049). The
// proof is only that the unit answers on villa-closed: the gateway holds a bearer install
// does not present, so a probe reaches its 401, which proves the listener without a route
// being served or an upstream called. That a model routes through it is measured on
// hardware, one completion per id, and recorded in the pull request.

const (
	// gatewayReadyTimeout bounds the wait after the unit starts: one small Go process in a
	// distroless image, so a unit that has not answered in a minute is broken.
	gatewayReadyTimeout = 60 * time.Second
	gatewayPollInterval = 2 * time.Second
)

// gatewayServiceName is villa-gateway's systemd service, derived from its unit name.
var gatewayServiceName = unitServiceName(orchestrate.GatewayContainerUnitName())

// gatewayReservedPorts is the host port villa-gateway publishes on while it is on, for the
// resident allocator to skip: a slot given that port would render two units on one port,
// which the render refuses (ADR-0049). Nothing is reserved while the gate is off.
func gatewayReservedPorts(cfg config.VillaConfig) []int {
	if !subsystem.GatewayOn(cfg) {
		return nil
	}
	return []int{cfg.GatewayHostPort()}
}

// liveGatewayProbe is the install wait's probe: the status row's own liveness read.
func liveGatewayProbe(context.Context) status.HealthState { return liveGatewayHealth() }

// waitGateway polls probe until the gateway answers or the deadline passes. A unit that is
// confidently down at the deadline is a FAIL, which refuses the install and rolls it back;
// one whose probe could not run, or that is still loading, is a WARN: an unevaluable
// signal is never reported as a confident failure.
func waitGateway(ctx context.Context, probe func(context.Context) status.HealthState, interval, timeout time.Duration) install.Proof {
	deadline := time.Now().Add(timeout)
	state := probe(ctx)
	for state != status.HealthReady && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return install.Proof{Status: preflight.StatusFail, Detail: "interrupted while waiting for villa-gateway to answer"}
		case <-time.After(interval):
		}
		state = probe(ctx)
	}
	switch state {
	case status.HealthReady:
		return install.Proof{Status: preflight.StatusPass, Detail: config.GatewayAddr + " answered on villa-closed"}
	case status.HealthDown:
		return install.Proof{Status: preflight.StatusFail, Detail: config.GatewayAddr + " did not answer on villa-closed"}
	}
	return install.Proof{Status: preflight.StatusWarn, Detail: config.GatewayAddr + " could not be confirmed up (" + string(state) + "); run `villa status` to see it"}
}
