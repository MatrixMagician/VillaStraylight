package main

import (
	"context"
	"testing"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
	"github.com/MatrixMagician/VillaStraylight/internal/status"
)

// TestLiveInstallWiresTheGateway: `--gateway` reaches Opts, and both seams the flow calls
// while the gate is on are wired, because a nil one would panic after the units were
// written and started (ADR-0049).
func TestLiveInstallWiresTheGateway(t *testing.T) {
	if newInstall().Flags().Lookup("gateway") == nil {
		t.Fatal("villa install has no --gateway flag")
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	d, err := liveInstallDeps(t.Context())
	if err != nil {
		t.Fatalf("liveInstallDeps: %v", err)
	}
	if d.WriteGatewayEnv == nil || d.ProveGateway == nil {
		t.Fatalf("liveInstallDeps leaves a gateway seam nil: env=%v proof=%v", d.WriteGatewayEnv != nil, d.ProveGateway != nil)
	}
}

// TestLiveStackDepsWireTheGateway: the stack apply's heal refuses a gateway-on config with
// no env writer wired, so the live wiring must carry it or every `villa up` would fail.
func TestLiveStackDepsWireTheGateway(t *testing.T) {
	if liveStackDeps().WriteGatewayEnv == nil {
		t.Fatal("liveStackDeps leaves WriteGatewayEnv unwired")
	}
}

// TestGatewayLivenessWait: install waits for the unit to answer on villa-closed, passes
// when it does, refuses on a unit that is confidently down, and only warns on a probe
// that could not run (typed-Unknown, never a false FAIL).
func TestGatewayLivenessWait(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state status.HealthState
		want  preflight.Status
	}{
		{"up", status.HealthReady, preflight.StatusPass},
		{"down", status.HealthDown, preflight.StatusFail},
		{"unknown", status.HealthUnknown, preflight.StatusWarn},
	} {
		got := waitGateway(context.Background(), func(context.Context) status.HealthState { return tc.state }, time.Millisecond, 5*time.Millisecond)
		if got.Status != tc.want {
			t.Errorf("%s: status = %v (%s), want %v", tc.name, got.Status, got.Detail, tc.want)
		}
	}
}

// TestGatewayLivenessWaitPollsUntilItAnswers: a unit still starting is polled, not failed.
func TestGatewayLivenessWaitPollsUntilItAnswers(t *testing.T) {
	calls := 0
	got := waitGateway(context.Background(), func(context.Context) status.HealthState {
		calls++
		if calls < 3 {
			return status.HealthDown
		}
		return status.HealthReady
	}, time.Millisecond, time.Second)
	if got.Status != preflight.StatusPass || calls != 3 {
		t.Errorf("status = %v after %d probes, want a pass on the third", got.Status, calls)
	}
}
