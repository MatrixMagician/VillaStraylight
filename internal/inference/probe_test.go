package inference

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/detect"
)

// sseChatHandler emulates an OpenAI-compatible streaming /v1/chat/completions
// answering the probe prompt: two content deltas then [DONE].
func sseChatHandler(w http.ResponseWriter, r *http.Request) {
	sseDeltas(w, "o", "k")
}

// sseDeltas streams each delta as one SSE chunk, then [DONE].
func sseDeltas(w http.ResponseWriter, deltas ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, d := range deltas {
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", d)
	}
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
}

// chatServer serves deltas on /v1/chat/completions and records the request body.
func chatServer(t *testing.T, deltas ...string) (*httptest.Server, *[]byte) {
	t.Helper()
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body, _ = io.ReadAll(r.Body)
		sseDeltas(w, deltas...)
	}))
	t.Cleanup(srv.Close)
	return srv, &body
}

// TestChatProbe: against an httptest server serving a streaming completion, the
// probe (via the reused internal/llm OpenAIClient) collects non-empty token deltas
// and reports success; a non-200 chat response is reported as a failure detail, not
// a panic.
func TestChatProbe(t *testing.T) {
	t.Run("streams tokens", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/chat/completions" {
				sseChatHandler(w, r)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		res := NewClient(srv.URL, "").GenerationProbe(t.Context(), "qwen3.5-0.8b")
		if !res.OK {
			t.Fatalf("GenerationProbe: OK=false, want true (detail=%q)", res.Detail)
		}
		if res.Tokens == 0 {
			t.Errorf("GenerationProbe: Tokens=0, want >0")
		}
	})

	// The 2026-09-11 re-vet (#209): a rebuilt backend streamed a reasoning block of
	// repeated "/" and the cutover was "proven" because tokens arrived. Arrival is
	// not an answer.
	t.Run("a single repeated byte is degenerate, not a pass", func(t *testing.T) {
		deltas := make([]string, 64)
		for i := range deltas {
			deltas[i] = "/"
		}
		srv, _ := chatServer(t, deltas...)

		res := NewClient(srv.URL, "").GenerationProbe(t.Context(), "qwen3.6-35b-a3b")
		if res.OK {
			t.Fatalf("GenerationProbe: OK=true on 64 tokens of %q, want false", "/")
		}
		if !strings.Contains(res.Detail, "degenerate") {
			t.Errorf("GenerationProbe: Detail=%q, want it to name degenerate output", res.Detail)
		}
	})

	t.Run("a reply without the expected answer fails and names it", func(t *testing.T) {
		srv, _ := chatServer(t, "Hel", "lo")

		res := NewClient(srv.URL, "").GenerationProbe(t.Context(), "qwen3.6-35b-a3b")
		if res.OK {
			t.Fatalf("GenerationProbe: OK=true on %q, want false", "Hello")
		}
		if !strings.Contains(res.Detail, `"ok"`) || !strings.Contains(res.Detail, "Hello") {
			t.Errorf("GenerationProbe: Detail=%q, want the expected answer and the reply named", res.Detail)
		}
	})

	// Measured on the dev host 2026-09-11: with thinking on, qwen3.6-35b-a3b spends
	// all of a 32-token budget reasoning and returns empty content, so the probe
	// disables thinking and bounds the reply, the shape internal/grounding uses.
	t.Run("the request bounds tokens and disables thinking", func(t *testing.T) {
		srv, body := chatServer(t, "ok")

		if res := NewClient(srv.URL, "").GenerationProbe(t.Context(), "qwen3.6-35b-a3b"); !res.OK {
			t.Fatalf("GenerationProbe: OK=false (detail=%q)", res.Detail)
		}
		var req struct {
			MaxTokens int            `json:"max_tokens"`
			Kwargs    map[string]any `json:"chat_template_kwargs"`
		}
		if err := json.Unmarshal(*body, &req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req.MaxTokens != 32 {
			t.Errorf("max_tokens = %d, want 32", req.MaxTokens)
		}
		if v, ok := req.Kwargs["enable_thinking"]; !ok || v != false {
			t.Errorf("chat_template_kwargs = %v, want enable_thinking=false", req.Kwargs)
		}
	})

	t.Run("non-200 is a failure detail not a panic", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "model not loaded", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		res := NewClient(srv.URL, "").GenerationProbe(t.Context(), "qwen3.5-0.8b")
		if res.OK {
			t.Errorf("GenerationProbe: OK=true on a non-200 chat, want false")
		}
		if res.Detail == "" {
			t.Errorf("GenerationProbe: empty Detail on failure, want a reported reason")
		}
	})
}

// TestPollHealth: /health returning 503 a few times then 200 is treated as ready
// (poll-until-200 with timeout); never-200-before-timeout is a readiness failure
// (Unknown), not a crash.
func TestPollHealth(t *testing.T) {
	t.Run("503 then 200 is ready", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/health" {
				http.NotFound(w, r)
				return
			}
			n := calls.Add(1)
			if n < 3 {
				http.Error(w, `{"status":"loading model"}`, http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}))
		defer srv.Close()

		ready := NewClient(srv.URL, "").pollHealth(t.Context(), 3*time.Second, 10*time.Millisecond)
		if !ready.Known || !ready.Value {
			t.Fatalf("pollHealth: ready=%+v, want Known+true after 503→200", ready)
		}
	})

	t.Run("never-200 before timeout is Unknown, not a crash", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"status":"loading model"}`, http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		ready := NewClient(srv.URL, "").pollHealth(t.Context(), 150*time.Millisecond, 10*time.Millisecond)
		if ready.Known {
			t.Errorf("pollHealth: Known=true on a never-ready server, want Unknown (could not evaluate readiness)")
		}
	})
}

// fakeProbeRunner is a Runner test double for the context-ceiling probe: it scripts
// Start, Health, Logs, and records whether Stop (teardown) was invoked.
type fakeProbeRunner struct {
	startErr error
	health   detect.Bool
	logs     string
	endpoint string
	stopped  atomic.Int32
}

func (f *fakeProbeRunner) Start(spec RunSpec) error { return f.startErr }
func (f *fakeProbeRunner) Stop() error              { f.stopped.Add(1); return nil }
func (f *fakeProbeRunner) Health() detect.Bool      { return f.health }
func (f *fakeProbeRunner) Endpoint() string         { return f.endpoint }
func (f *fakeProbeRunner) Logs() (string, bool)     { return f.logs, f.logs != "" }
func (f *fakeProbeRunner) didStop() bool            { return f.stopped.Load() > 0 }

// TestContextProbe: a ceiling container that "fails to allocate" (stderr marker) or
// never reaches /health before timeout is CLASSIFIED as an OOM/hang finding (typed
// result), teardown is invoked, and no error/panic propagates.
func TestContextProbe(t *testing.T) {
	stressSpec := RunSpec{ContainerName: "villa-inf-ceiling", ModelFile: "m.gguf", ModelsDir: "/models", ContextLen: 131072}

	t.Run("allocation failure is an OOM cliff finding with teardown", func(t *testing.T) {
		fr := &fakeProbeRunner{
			health: detect.UnknownBool("never became ready", ""),
			logs:   "ggml_backend_cuda_buffer_type_alloc_buffer: allocating 12288.00 MiB on device 0: cudaMalloc failed: out of memory\nfailed to allocate buffer",
		}
		res := contextCeilingProbe(t.Context(), fr, stressSpec, 100*time.Millisecond, 10*time.Millisecond)
		if res.Status != StatusWarn {
			t.Errorf("ceiling OOM: Status=%v, want WARN (classified finding, not crash/PASS)", res.Status)
		}
		if !res.CliffFound {
			t.Errorf("ceiling OOM: CliffFound=false, want true")
		}
		if !fr.didStop() {
			t.Errorf("ceiling probe must tear down the stress container")
		}
	})

	t.Run("hang (never ready, no marker) is a finding with teardown", func(t *testing.T) {
		fr := &fakeProbeRunner{
			health: detect.UnknownBool("never became ready", ""),
			logs:   "loading model...\nstill loading",
		}
		res := contextCeilingProbe(t.Context(), fr, stressSpec, 100*time.Millisecond, 10*time.Millisecond)
		if res.Status != StatusWarn {
			t.Errorf("ceiling hang: Status=%v, want WARN", res.Status)
		}
		if !res.CliffFound {
			t.Errorf("ceiling hang: CliffFound=false, want true (hang is a reported cliff)")
		}
		if !fr.didStop() {
			t.Errorf("ceiling probe must tear down on hang")
		}
	})

	t.Run("clears the ceiling when healthy", func(t *testing.T) {
		fr := &fakeProbeRunner{health: detect.KnownBool(true, "/health")}
		res := contextCeilingProbe(t.Context(), fr, stressSpec, 100*time.Millisecond, 10*time.Millisecond)
		if res.Status != StatusPass {
			t.Errorf("ceiling clears: Status=%v, want PASS", res.Status)
		}
		if res.CliffFound {
			t.Errorf("ceiling clears: CliffFound=true, want false (it became ready)")
		}
		if !fr.didStop() {
			t.Errorf("ceiling probe must always tear down")
		}
	})

	t.Run("start failure is classified, not propagated as a crash", func(t *testing.T) {
		fr := &fakeProbeRunner{startErr: fmt.Errorf("podman: no such image")}
		res := contextCeilingProbe(t.Context(), fr, stressSpec, 100*time.Millisecond, 10*time.Millisecond)
		if res.Status != StatusWarn {
			t.Errorf("ceiling start-fail: Status=%v, want WARN (classified)", res.Status)
		}
		if !fr.didStop() {
			t.Errorf("ceiling probe must tear down even when Start failed")
		}
	})
}

// stressContextFor must derive a stress ctx near the envelope ceiling from the
// recommend-computed fit terms without exceeding the envelope's reach, and must be
// strictly greater than the recommend ctx (it pushes toward the ceiling).
func TestStressContextFor(t *testing.T) {
	// recommend ctx 4096, weight 491400032, kv@4096 ~ 100MiB, headroom ~ 7GiB,
	// envelope 62 GiB → there is headroom to push ctx well above 4096.
	const (
		recCtx     = 4096
		weight     = uint64(491400032)
		kvAtRecCtx = uint64(100 << 20)
		headroom   = uint64(7 << 30)
		envelope   = uint64(62 << 30)
	)
	// maxCtx 0 = uncapped, isolating the memory-bound math this case exercises.
	stress := stressContextFor(recCtx, weight, kvAtRecCtx, headroom, envelope, 0)
	if stress <= recCtx {
		t.Errorf("stressContextFor = %d, want > recommend ctx %d (must push toward the ceiling)", stress, recCtx)
	}
	// The stress ctx's modelled total must not blow past the envelope by construction.
	kvAtStress := kvAtRecCtx * uint64(stress) / uint64(recCtx)
	total := weight + kvAtStress + headroom
	if total > envelope {
		t.Errorf("stressContextFor: modelled total %d exceeds envelope %d (must approach, not exceed)", total, envelope)
	}
}

// TestStressContextForCapsAtModelMax guards the live on-hardware finding: a small
// model's tiny per-token KV makes the memory-bound ceiling millions of tokens, but
// the probe must never exceed the model's trained max context (default_ctx) — else
// it reports a multi-million-token "ceiling cleared" the model never actually ran
// (llama.cpp silently clamps a ctx above n_ctx_train).
func TestStressContextForCapsAtModelMax(t *testing.T) {
	const (
		weight   = uint64(491400032)
		headroom = uint64(7 << 30)
		envelope = uint64(62 << 30)
		modelMax = 32768
	)
	// recCtx already at the model max + huge envelope → must stay at the max, not
	// balloon into the millions.
	atMax := stressContextFor(modelMax, weight, uint64(400<<20), headroom, envelope, modelMax)
	if atMax != modelMax {
		t.Errorf("stressContextFor(recCtx==modelMax) = %d, want %d (capped at the rated max, not a memory-bound millions)", atMax, modelMax)
	}

	// Room to grow below the cap: recCtx 8192, model max 32768 → grow toward the cap
	// but never past it.
	grow := stressContextFor(8192, weight, uint64(100<<20), headroom, envelope, modelMax)
	if grow > modelMax {
		t.Errorf("stressContextFor = %d, want <= model max %d", grow, modelMax)
	}
	if grow <= 8192 {
		t.Errorf("stressContextFor = %d, want > recCtx 8192 (push toward the capped ceiling)", grow)
	}
}

// TestStressContextForCountsPromptCache guards ADR-0021: every chat llama-server may
// hold PromptCacheBytes of prompt cache, and the fit counts it, so the ceiling probe
// must not size a stress context out of the bytes the cache already owns.
func TestStressContextForCountsPromptCache(t *testing.T) {
	const (
		recCtx     = 1000
		weight     = uint64(10 << 30)
		kvAtRecCtx = uint64(1 << 30)
		headroom   = uint64(1 << 30)
		envelope   = uint64(22 << 30)
	)
	// Budget = 22 - (10 + 1 + 8 cache) = 3 GiB of KV at 1 GiB per 1000 tokens.
	if PromptCacheBytes != 8<<30 {
		t.Fatalf("PromptCacheBytes = %d, test literal assumes 8 GiB", PromptCacheBytes)
	}
	if got, want := stressContextFor(recCtx, weight, kvAtRecCtx, headroom, envelope, 0), 3000; got != want {
		t.Errorf("stressContextFor = %d, want %d (cache term bounds the ceiling)", got, want)
	}
}
