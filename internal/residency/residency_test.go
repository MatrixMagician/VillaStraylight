package residency

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
)

// fakeDeps records what the protocol drove and returns canned signals. Every field
// has a working default, so a test overrides only the seam it is about.
type fakeDeps struct {
	ready        detect.Bool
	chat         inference.ChatResult
	busy         []detect.Int // consumed one per sample; the last value repeats
	busyIdx      atomic.Int32
	gtt          detect.Bytes
	journal      string
	journalFound bool
	verdict      inference.Verdict

	// chatDelay holds the generation probe open so the sampler ticks during it.
	chatDelay time.Duration
	// partialTokens is how many tokens the probe had streamed when its context
	// ended; the live probe reports this on a cancelled stream.
	partialTokens int

	folded    inference.RunningOffloadInput
	foldCalls int
	generated string
	journaled string
}

func newFakeDeps() *fakeDeps {
	return &fakeDeps{
		ready:        detect.KnownBool(true, "test"),
		chat:         inference.ChatResult{OK: true, Tokens: 7},
		busy:         []detect.Int{detect.KnownInt(84, "test")},
		gtt:          detect.KnownBytes(20<<30, "test"),
		journal:      "load_tensors: Vulkan0 model buffer size = 21504.49 MiB",
		journalFound: true,
		verdict:      inference.Verdict{Status: inference.StatusPass, Detail: "offload proven"},
	}
}

func (f *fakeDeps) deps() Deps {
	return Deps{
		PollHealth: func(context.Context, time.Duration) detect.Bool { return f.ready },
		Generate: func(ctx context.Context, modelID string) inference.ChatResult {
			f.generated = modelID
			if f.chatDelay > 0 {
				select {
				case <-time.After(f.chatDelay):
				case <-ctx.Done():
					return inference.ChatResult{Tokens: f.partialTokens, Detail: ctx.Err().Error()}
				}
			}
			return f.chat
		},
		GPUBusy: func() detect.Int {
			i := int(f.busyIdx.Add(1)) - 1
			if i >= len(f.busy) {
				i = len(f.busy) - 1
			}
			return f.busy[i]
		},
		GTTUsed: func() detect.Bytes { return f.gtt },
		Journal: func(service string) (string, bool) {
			f.journaled = service
			return f.journal, f.journalFound
		},
		Fold: func(in inference.RunningOffloadInput) inference.Verdict {
			f.folded = in
			f.foldCalls++
			return f.verdict
		},
	}
}

func target() Target {
	return Target{
		Service:        "villa-llama.service",
		ModelID:        "qwen3-30b",
		ModelFile:      "qwen3-30b-Q4_K_M.gguf",
		ContextLen:     8192,
		WeightBytes:    21 << 30,
		SampleInterval: time.Millisecond,
	}
}

// TestUnevaluableSignalWarnsAndContradictedFails is the honesty invariant ADR-0001
// turns on, and the reason Prove returns a tri-state rather than a boolean: an
// unevaluable signal warns, a contradicted signal fails, and neither is manufactured
// from the other. Prove returns the fold's verdict verbatim, so a WARN is never
// hardened into a FAIL on the way out.
func TestUnevaluableSignalWarnsAndContradictedFails(t *testing.T) {
	t.Run("unevaluable signal yields Warn", func(t *testing.T) {
		f := newFakeDeps()
		f.verdict = inference.Verdict{Status: inference.StatusWarn, Detail: "journal carried no load_tensors line"}

		v := Prove(t.Context(), f.deps(), target())

		if v.Status != inference.StatusWarn {
			t.Fatalf("an unevaluable residency signal must WARN, got %v (%q)", v.Status, v.Detail)
		}
		if v.Detail != "journal carried no load_tensors line" {
			t.Errorf("the fold's detail must survive verbatim, got %q", v.Detail)
		}
	})

	t.Run("contradicted signal yields Fail", func(t *testing.T) {
		f := newFakeDeps()
		f.verdict = inference.Verdict{Status: inference.StatusFail, Detail: "CPU buffer only — silent CPU fallback"}

		v := Prove(t.Context(), f.deps(), target())

		if v.Status != inference.StatusFail {
			t.Fatalf("a contradicted residency signal must FAIL, got %v (%q)", v.Status, v.Detail)
		}
	})

	t.Run("both are a non-pass cutover, and the distinction survives in the detail", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			in   inference.Verdict
		}{
			{"warn", inference.Verdict{Status: inference.StatusWarn, Detail: "could not evaluate"}},
			{"fail", inference.Verdict{Status: inference.StatusFail, Detail: "contradicted"}},
		} {
			got := Cutover(tc.in)
			if got.Pass() {
				t.Errorf("%s: a non-pass residency verdict must never commit a cutover", tc.name)
			}
			if got.Detail != tc.in.Detail {
				t.Errorf("%s: cutover erased the detail (%q -> %q)", tc.name, tc.in.Detail, got.Detail)
			}
		}
		if !Cutover(inference.Verdict{Status: inference.StatusPass}).Pass() {
			t.Error("a true residency PASS must commit the cutover")
		}
	})
}

// TestNeverReadyFailsBeforeProbing locks the load_tensors-hang guard: a server that
// does not become ready is a FAIL, and the protocol never goes on to probe or fold
// (which is what would turn a hang into an infinite wait).
func TestNeverReadyFailsBeforeProbing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ready detect.Bool
	}{
		{"unknown readiness", detect.UnknownBool("health endpoint unreachable", "")},
		{"negative readiness", detect.KnownBool(false, "test")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDeps()
			f.ready = tc.ready

			v := Prove(t.Context(), f.deps(), target())

			if v.Status != inference.StatusFail {
				t.Fatalf("a never-ready server must FAIL, got %v", v.Status)
			}
			if f.generated != "" {
				t.Error("a never-ready server must not be probed")
			}
			if f.foldCalls != 0 {
				t.Error("a never-ready server must not reach the residency fold")
			}
		})
	}
}

type unitReading struct {
	state    string
	restarts int
}

// unitScript is a fake UnitState that replays one reading per call and repeats the
// last. It counts its reads so a test can see the watch ran.
func unitScript(reads ...unitReading) (func(string) (string, int, bool), *atomic.Int32) {
	var n atomic.Int32
	return func(string) (string, int, bool) {
		i := int(n.Add(1)) - 1
		if i >= len(reads) {
			i = len(reads) - 1
		}
		return reads[i].state, reads[i].restarts, true
	}, &n
}

// blockedHealth is a PollHealth that never answers until the proof cancels it, the
// way the live poll behaves against a unit that is up but not serving.
func blockedHealth(ctx context.Context, _ time.Duration) detect.Bool {
	<-ctx.Done()
	return detect.KnownBool(false, "not 200 before timeout")
}

// TestFailedUnitEndsTheReadyWaitEarly (#446): a unit that goes `failed` while the
// proof waits for /health is a FAIL at once, naming the unit's last journal line,
// not a full-window timeout blamed on a load_tensors hang.
func TestFailedUnitEndsTheReadyWaitEarly(t *testing.T) {
	f := newFakeDeps()
	f.journal = "Nov 30 12:00:00 host villa-llama[41]: starting\nNov 30 12:00:01 host villa-llama[41]: error: invalid argument: --spec-type\n\n"
	d := f.deps()
	d.PollHealth = blockedHealth
	var reads *atomic.Int32
	d.UnitState, reads = unitScript(unitReading{"active", 0}, unitReading{"failed", 0})

	tgt := target()
	tgt.ReadyTimeout = 30 * time.Second
	tgt.UnitPollInterval = 5 * time.Millisecond

	start := time.Now()
	v := Prove(t.Context(), d, tgt)

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("waited %v; a failed unit must end the wait before the deadline", elapsed)
	}
	if v.Status != inference.StatusFail {
		t.Fatalf("a failed unit must FAIL, got %v", v.Status)
	}
	for _, want := range []string{"villa-llama.service", "failed", "error: invalid argument: --spec-type"} {
		if !strings.Contains(v.Detail, want) {
			t.Errorf("detail %q does not name %q", v.Detail, want)
		}
	}
	if strings.Contains(v.Detail, "load_tensors hang") {
		t.Errorf("detail %q blames a hang for a unit that crashed", v.Detail)
	}
	if f.generated != "" || f.foldCalls != 0 {
		t.Error("a failed unit must not be probed or folded")
	}
	if reads.Load() < 2 {
		t.Errorf("unit state read %d times, want at least 2", reads.Load())
	}
}

// TestRisingRestartCountEndsTheReadyWaitEarly (#446): a crash-looping unit is
// `activating` between restarts, never `failed`, so the restart count rising during
// the wait is the signal. The count it started at is the baseline, not a failure.
func TestRisingRestartCountEndsTheReadyWaitEarly(t *testing.T) {
	f := newFakeDeps()
	f.journal = "podman: Error: crun: exec: not found"
	d := f.deps()
	d.PollHealth = blockedHealth
	d.UnitState, _ = unitScript(unitReading{"active", 2}, unitReading{"activating", 2}, unitReading{"activating", 3})

	tgt := target()
	tgt.ReadyTimeout = 30 * time.Second
	tgt.UnitPollInterval = 5 * time.Millisecond

	v := Prove(t.Context(), d, tgt)

	if v.Status != inference.StatusFail {
		t.Fatalf("a restarting unit must FAIL, got %v", v.Status)
	}
	for _, want := range []string{"restarted", "crun: exec: not found"} {
		if !strings.Contains(v.Detail, want) {
			t.Errorf("detail %q does not name %q", v.Detail, want)
		}
	}
}

// TestActiveUnitThatNeverAnswersKeepsTheTimeoutWording (#446): a unit that stays
// active and never answers /health IS the load_tensors-hang case, so it keeps the
// timeout path and its wording, and a steady restart count is not a crash.
func TestActiveUnitThatNeverAnswersKeepsTheTimeoutWording(t *testing.T) {
	f := newFakeDeps()
	d := f.deps()
	d.PollHealth = blockedHealth
	d.UnitState, _ = unitScript(unitReading{"active", 4})

	tgt := target()
	tgt.ReadyTimeout = 60 * time.Millisecond
	tgt.UnitPollInterval = 5 * time.Millisecond

	v := Prove(t.Context(), d, tgt)

	if v.Status != inference.StatusFail || !strings.Contains(v.Detail, "possible load_tensors hang") {
		t.Fatalf("got %v %q, want the timeout FAIL with the hang wording", v.Status, v.Detail)
	}
}

// TestUnreadableUnitStateNeverFailsAReadyServer: the unit watch guards the ready
// wait only, and an unreadable unit state is an absent signal, never a failure.
func TestUnreadableUnitStateNeverFailsAReadyServer(t *testing.T) {
	f := newFakeDeps()
	d := f.deps()
	d.UnitState = func(string) (string, int, bool) { return "", 0, false }

	tgt := target()
	tgt.UnitPollInterval = time.Millisecond

	if v := Prove(t.Context(), d, tgt); v.Status != inference.StatusPass {
		t.Fatalf("an unreadable unit state must not fail a ready server, got %v %q", v.Status, v.Detail)
	}
}

// TestTokenlessProbeFailsAndNeverFolds: ready plus health-200 is not offload. A
// probe that streams no tokens is a FAIL, and it must not reach the fold, where a
// stale journal could otherwise produce a PASS on a stack that generated nothing.
func TestTokenlessProbeFailsAndNeverFolds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		chat       inference.ChatResult
		wantDetail string
	}{
		{"zero tokens", inference.ChatResult{OK: true, Tokens: 0}, "generation probe returned no tokens"},
		{"probe error", inference.ChatResult{OK: false, Detail: "connection refused"}, "generation probe failed: connection refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDeps()
			f.chat = tc.chat

			v := Prove(t.Context(), f.deps(), target())

			if v.Status != inference.StatusFail {
				t.Fatalf("a tokenless probe must FAIL, got %v", v.Status)
			}
			if v.Detail != tc.wantDetail {
				t.Errorf("detail = %q, want %q", v.Detail, tc.wantDetail)
			}
			if f.foldCalls != 0 {
				t.Error("a tokenless probe must never reach the residency fold — a stale journal would read as PASS")
			}
		})
	}
}

// TestDegenerateGenerationFailsTheCutover is issue #209: a backend that streams 64
// tokens of "/" with no answer must not prove a cutover. The real generation probe
// is wired against a fake endpoint so the refusal is the composed behaviour every
// transactional verb gates on, not a canned ChatResult.
func TestDegenerateGenerationFailsTheCutover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 64 {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"/\"}}]}\n\n")
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	f := newFakeDeps()
	d := f.deps()
	d.Generate = inference.NewClient(srv.URL, "").GenerationProbe

	v := ProveCutover(t.Context(), d, target())

	if v.Pass() {
		t.Fatalf("a degenerate stream must not pass the cutover, got %+v", v)
	}
	if !strings.Contains(v.Detail, "degenerate") {
		t.Errorf("Detail=%q, want it to name degenerate output", v.Detail)
	}
	if f.foldCalls != 0 {
		t.Errorf("fold ran %d time(s) after a failed probe, want 0", f.foldCalls)
	}
}

// TestSamplesBusyDuringTheDecodeAndKeepsMax is the reason the sampler exists: a
// single post-probe read can miss a short decode's busy window. The probe is held
// open while the ticker fires, and the MAXIMUM reading — not the last one, which
// here is the idle zero — reaches the fold.
func TestSamplesBusyDuringTheDecodeAndKeepsMax(t *testing.T) {
	f := newFakeDeps()
	f.chatDelay = 40 * time.Millisecond
	f.busy = []detect.Int{
		detect.KnownInt(0, "pre-decode idle"),
		detect.KnownInt(97, "mid-decode"),
		detect.KnownInt(0, "post-decode idle"),
	}

	Prove(t.Context(), f.deps(), target())

	if f.foldCalls != 1 {
		t.Fatalf("fold called %d times, want 1", f.foldCalls)
	}
	got := f.folded.GPUBusyPercent
	if !got.Known || got.Value != 97 {
		t.Errorf("the fold must receive the MAX in-flight busy reading (97), got %+v", got)
	}
	if f.busyIdx.Load() < 3 {
		t.Errorf("busy was sampled %d times, want at least 3 (up-front, on-tick, at-completion)", f.busyIdx.Load())
	}
}

// TestUnreadableJournalIsUnknownNotNegative: a journal that cannot be read is an
// absent signal, not evidence of CPU fallback. The protocol passes empty text to the
// fold, which types it as Unknown, rather than short-circuiting to a FAIL of its own.
func TestUnreadableJournalIsUnknownNotNegative(t *testing.T) {
	f := newFakeDeps()
	f.journal = ""
	f.journalFound = false
	f.verdict = inference.Verdict{Status: inference.StatusWarn, Detail: "residency could not be evaluated"}

	v := Prove(t.Context(), f.deps(), target())

	if f.foldCalls != 1 {
		t.Fatalf("an unreadable journal must still reach the fold, called %d times", f.foldCalls)
	}
	if f.folded.JournalText != "" {
		t.Errorf("JournalText = %q, want empty (the fold types absence as Unknown)", f.folded.JournalText)
	}
	if v.Status != inference.StatusWarn {
		t.Errorf("an unreadable journal must not be reported as a contradicted signal, got %v", v.Status)
	}
}

// TestTargetDrivesTheProtocol proves Target is the whole of what varies between the
// five former copies: each field lands where the fold and the probe expect it.
// Coding mode is the case that matters — it proves the SERVED coder model at the
// resolved agent ctx, not the chat model at the chat ctx.
func TestTargetDrivesTheProtocol(t *testing.T) {
	f := newFakeDeps()
	tgt := target()
	tgt.ModelID = "qwen3-coder-30b"
	tgt.ModelFile = "qwen3-coder-30b-Q4_K_M.gguf"
	tgt.ContextLen = 32768
	tgt.WeightBytes = 17 << 30
	tgt.Service = "villa-llama.service"
	tgt.Markers = inference.ResidencyMarkers{DeviceToken: "TEST0", FaultString: "TEST-ABORT"}

	Prove(t.Context(), f.deps(), tgt)

	if f.generated != tgt.ModelID {
		t.Errorf("probed model %q, want the SERVED model %q", f.generated, tgt.ModelID)
	}
	if f.journaled != tgt.Service {
		t.Errorf("journaled %q, want %q", f.journaled, tgt.Service)
	}
	if f.folded.ConfigModel != tgt.ModelFile {
		t.Errorf("ConfigModel = %q, want the resolved GGUF FILENAME %q — the id makes the drift overlay misfire", f.folded.ConfigModel, tgt.ModelFile)
	}
	if f.folded.ConfigContext != tgt.ContextLen {
		t.Errorf("ConfigContext = %d, want the SERVED ctx %d", f.folded.ConfigContext, tgt.ContextLen)
	}
	if f.folded.WeightBytes != tgt.WeightBytes {
		t.Errorf("WeightBytes = %d, want %d", f.folded.WeightBytes, tgt.WeightBytes)
	}
	if f.folded.Markers != tgt.Markers {
		t.Errorf("Markers = %+v, want the backend-owned markers %+v", f.folded.Markers, tgt.Markers)
	}
	if f.folded.GTTUsedBytes != f.gtt {
		t.Errorf("GTTUsedBytes = %+v, want the sampled floor %+v", f.folded.GTTUsedBytes, f.gtt)
	}
}

// TestDeadlineFailsRatherThanHanging: the whole proof shares one deadline, so a
// probe that never returns is a bounded FAIL rather than an infinite wait.
func TestDeadlineFailsRatherThanHanging(t *testing.T) {
	f := newFakeDeps()
	f.chatDelay = time.Hour

	tgt := target()
	tgt.ReadyTimeout = 30 * time.Millisecond

	start := time.Now()
	v := Prove(t.Context(), f.deps(), tgt)
	elapsed := time.Since(start)

	if v.Status != inference.StatusFail {
		t.Fatalf("a probe that never returns must FAIL, got %v", v.Status)
	}
	if elapsed > 5*time.Second {
		t.Errorf("the proof waited %v; it must be bounded by ReadyTimeout", elapsed)
	}
	if f.foldCalls != 0 {
		t.Error("a timed-out probe must never reach the residency fold")
	}
}

// TestProveCutoverIsProveThenMap pins the one-call entry point the three
// transactional callers use.
func TestProveCutoverIsProveThenMap(t *testing.T) {
	f := newFakeDeps()
	if got := ProveCutover(t.Context(), f.deps(), target()); got.Status != prove.StatusPass {
		t.Errorf("a proven stack must commit the cutover, got %+v", got)
	}

	f = newFakeDeps()
	f.verdict = inference.Verdict{Status: inference.StatusWarn, Detail: "unevaluable"}
	if got := ProveCutover(t.Context(), f.deps(), target()); got.Pass() {
		t.Error("an unevaluable residency verdict must not commit the cutover")
	}
}

// TestPostReadyTimeoutStatesWhatVillaObserved: once /health answered, a generation
// probe that runs past the deadline is reported as what villa saw (ready, did not
// finish, N tokens streamed) and does NOT name a load hang or CPU fallback, which
// no residency signal has been read to support yet.
func TestPostReadyTimeoutStatesWhatVillaObserved(t *testing.T) {
	f := newFakeDeps()
	f.chatDelay = time.Hour
	f.partialTokens = 5

	tgt := target()
	tgt.ReadyTimeout = 50 * time.Millisecond

	v := Prove(t.Context(), f.deps(), tgt)

	if v.Status != inference.StatusFail {
		t.Fatalf("status = %v, want FAIL", v.Status)
	}
	for _, want := range []string{"/health", "did not finish within", "5 tokens had streamed"} {
		if !strings.Contains(v.Detail, want) {
			t.Errorf("detail %q lacks %q", v.Detail, want)
		}
	}
	for _, banned := range []string{"load_tensors", "CPU-fallback"} {
		if strings.Contains(v.Detail, banned) {
			t.Errorf("detail %q names %q with no residency signal behind it", v.Detail, banned)
		}
	}
}

// TestStallDetailWithoutCountSaysSo: a client that cannot report streamed tokens
// yields "no token count available", never an invented number.
func TestStallDetailWithoutCountSaysSo(t *testing.T) {
	got := StallDetail(5*time.Minute, 0, false)
	if !strings.Contains(got, "no token count available") || !strings.Contains(got, "5m0s") {
		t.Errorf("detail = %q", got)
	}
	if strings.Contains(got, "0 tokens") {
		t.Errorf("detail %q invented a count", got)
	}
}
