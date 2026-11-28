package voice

// offload.go is where the voice proof asks where whisper ran (#332). An agreeing
// round trip proves the pair works, not that villa-stt transcribed on the GPU: with
// its GPU devices lost, whisper falls back to the CPU and still hears the
// sentence, slower. ADR-0001's rule is that such a fallback is a FAIL, so the round
// trip is run as the drive of residency.Prove, unchanged, the way the image proof
// runs its txt2img: GPU busy is sampled while the round trip runs, and the fold
// reads villa-stt's journal.

import (
	"context"
	"fmt"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/residency"
	"github.com/MatrixMagician/VillaStraylight/internal/verify"
)

// ProveOnGPU runs Prove as the residency drive and folds the placement verdict
// into it. Readiness is Prove's own bounded retry, so r.PollHealth and r.Generate
// are set here and the caller's values are ignored.
//
//   - a round trip that did not pass is returned as it was;
//   - a passing round trip the fold never judged (t's deadline came first) is a
//     Reject;
//   - placement PASS is a Pass, FAIL (a CPU fallback) is a Fail with the
//     remediation, and WARN is a Reject: an unreadable placement proves nothing;
//   - a round trip that did not pass while villa-stt's last exit was a death by
//     signal is a Fail naming the crash (#475): a crash-looping unit only ever
//     reads as unreachable, which would otherwise be a Reject. exitStatus reads
//     that last exit status; nil skips the check.
func ProveOnGPU(ctx context.Context, newDriver func(context.Context) Driver, r residency.Deps, t residency.Target, exitStatus func() string) verify.Proof {
	trips := make(chan verify.Proof, 1)
	r.PollHealth = func(context.Context, time.Duration) detect.Bool {
		return detect.KnownBool(true, "the round trip retries a unit that is still starting")
	}
	r.Generate = func(gctx context.Context, _ string) inference.ChatResult {
		trip := Prove(gctx, newDriver(gctx))
		trips <- trip
		return inference.ChatResult{OK: trip.Status == verify.Pass, Tokens: 1, Detail: trip.Detail}
	}
	fold, folded := r.Fold, false
	r.Fold = func(in inference.RunningOffloadInput) inference.Verdict {
		folded = true
		return fold(in)
	}
	v := residency.Prove(ctx, r, t)

	select {
	case trip := <-trips:
		if trip.Status != verify.Pass {
			return crashed(trip, exitStatus)
		}
		if folded {
			return placement(trip, v)
		}
	default:
	}
	return verify.Proof{Status: verify.Reject, Detail: fmt.Sprintf("the round trip did not finish (%s)", v.Detail) + checkSTT}
}

// crashed turns a round trip that did not pass into a Fail when villa-stt's last
// exit was a death by signal, and returns it unchanged otherwise.
func crashed(trip verify.Proof, exitStatus func() string) verify.Proof {
	if exitStatus == nil {
		return trip
	}
	status := exitStatus()
	if !inference.WhisperCrashed(status) {
		return trip
	}
	return verify.Proof{Status: verify.Fail, Detail: fmt.Sprintf("villa-stt crashed (exit status %s): %s", status, inference.WhisperCrashRemediation) + checkSTT}
}

// placement maps the fold's verdict over a passing round trip.
func placement(trip verify.Proof, v inference.Verdict) verify.Proof {
	switch v.Status {
	case inference.StatusPass:
		return verify.Proof{Status: verify.Pass, Detail: trip.Detail + "; whisper on the GPU: " + v.Detail}
	case inference.StatusFail:
		return verify.Proof{Status: verify.Fail, Detail: fmt.Sprintf("whisper is not running on the GPU (%s): %s", v.Detail, v.Remediation) + checkSTT}
	default:
		return verify.Proof{Status: verify.Reject, Detail: fmt.Sprintf("could not tell where whisper runs (%s)", v.Detail) + checkSTT}
	}
}
