package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/inference"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
	"github.com/MatrixMagician/VillaStraylight/internal/verify"
	"github.com/MatrixMagician/VillaStraylight/internal/voice"
)

// TestClassifyVoiceCurl: an HTTP error status means the unit was reached and
// answered, which the proof may call a Fail; every other non-zero outcome (a refused
// connection, a timeout, a helper that never started) means nothing was measured,
// which must stay a Reject.
func TestClassifyVoiceCurl(t *testing.T) {
	ran := errors.New("exit status N")
	for _, tc := range []struct {
		name        string
		code        int
		err         error
		wantErr     bool
		unreachable bool
	}{
		{"exit 0", 0, nil, false, false},
		{"HTTP error status (22)", 22, ran, true, false},
		{"could not resolve host (6)", 6, ran, true, true},
		{"connection refused (7)", 7, ran, true, true},
		{"timed out (28)", 28, ran, true, true},
		{"curl absent in the helper (127)", 127, ran, true, true},
		{"helper never started (-1)", -1, ran, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyVoiceCurl(tc.code, tc.err)
			if (err != nil) != tc.wantErr {
				t.Fatalf("classifyVoiceCurl(%d) = %v, want an error: %v", tc.code, err, tc.wantErr)
			}
			if got := errors.Is(err, voice.ErrUnreachable); got != tc.unreachable {
				t.Errorf("classifyVoiceCurl(%d) unreachable = %v, want %v (err %v)", tc.code, got, tc.unreachable, err)
			}
		})
	}
}

// curlCall is one request the voice driver handed the curl seam.
type curlCall struct {
	stdin []byte
	args  []string
}

// fakeVoiceCurl answers by URL: the TTS route returns ttsOut with ttsCode, the STT
// route sttOut with sttCode. Every call is recorded.
type fakeVoiceCurl struct {
	ttsOut  []byte
	ttsCode int
	sttOut  []byte
	sttCode int
	calls   []curlCall
}

func (f *fakeVoiceCurl) run(stdin []byte, args []string) ([]byte, int, error) {
	f.calls = append(f.calls, curlCall{stdin: stdin, args: args})
	out, code := f.sttOut, f.sttCode
	if contains(args, voice.TTS.RouteURL()) {
		out, code = f.ttsOut, f.ttsCode
	}
	if code != 0 {
		return out, code, errors.New("curl failed")
	}
	return out, 0, nil
}

// argAfter returns the argument following flag, or "".
func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// TestVoiceDriverRoundTrip drives voice.Prove through the live driver's request
// shapes with only curl faked: the sentence goes to villa-tts's speech route as
// JSON naming the rendered model and voice, and the audio that comes back goes to
// villa-stt's transcription route on stdin.
func TestVoiceDriverRoundTrip(t *testing.T) {
	wav := []byte("RIFF....WAVEfmt ")

	t.Run("a faithful transcript passes", func(t *testing.T) {
		curl := &fakeVoiceCurl{ttsOut: wav, sttOut: []byte(`{"text":" The quick brown fox jumps over the lazy dog, and the small cat sleeps in the warm sun."}`)}
		p := voice.Prove(context.Background(), voiceDriver(curl.run, nil))
		if p.Status != verify.Pass {
			t.Fatalf("status = %v, want pass (detail %q)", p.Status, p.Detail)
		}
		if len(curl.calls) != 2 {
			t.Fatalf("want one speak and one transcribe, got %d calls", len(curl.calls))
		}

		speak := curl.calls[0]
		if speak.stdin != nil {
			t.Errorf("the speak leg sends its body with -d, not on stdin")
		}
		if !contains(speak.args, voice.TTS.RouteURL()) || argAfter(speak.args, "-X") != "POST" {
			t.Errorf("the speak leg must POST to %s; args = %q", voice.TTS.RouteURL(), speak.args)
		}
		var body map[string]string
		if err := json.Unmarshal([]byte(argAfter(speak.args, "-d")), &body); err != nil {
			t.Fatalf("the speak body is not JSON: %v; args = %q", err, speak.args)
		}
		want := map[string]string{
			"model":           orchestrate.TTSModel(),
			"voice":           orchestrate.TTSVoice(),
			"input":           voice.ProofSentence,
			"response_format": "wav",
		}
		for k, v := range want {
			if body[k] != v {
				t.Errorf("speak body %q = %q, want %q", k, body[k], v)
			}
		}

		listen := curl.calls[1]
		if string(listen.stdin) != string(wav) {
			t.Errorf("the transcribe leg must pipe the spoken audio on stdin, got %q", listen.stdin)
		}
		if !contains(listen.args, voice.STT.RouteURL()) || !contains(listen.args, "file=@-;filename=probe.wav;type=audio/wav") {
			t.Errorf("the transcribe leg must post the stdin audio as the file field to %s; args = %q", voice.STT.RouteURL(), listen.args)
		}
	})

	t.Run("an unreachable villa-stt is a reject naming it", func(t *testing.T) {
		curl := &fakeVoiceCurl{ttsOut: wav, sttCode: 7}
		p := voice.Prove(context.Background(), voiceDriver(curl.run, nil))
		if p.Status != verify.Reject {
			t.Fatalf("status = %v, want reject (detail %q)", p.Status, p.Detail)
		}
		if !strings.Contains(p.Detail, "villa-stt could not be reached") {
			t.Errorf("detail = %q, want it to name villa-stt", p.Detail)
		}
	})

	t.Run("an error status from villa-tts is a fail", func(t *testing.T) {
		curl := &fakeVoiceCurl{ttsCode: 22}
		p := voice.Prove(context.Background(), voiceDriver(curl.run, nil))
		if p.Status != verify.Fail {
			t.Fatalf("status = %v, want fail (detail %q)", p.Status, p.Detail)
		}
		if !strings.Contains(p.Detail, "villa-tts answered with an error") {
			t.Errorf("detail = %q, want it to name villa-tts", p.Detail)
		}
	})

	t.Run("an unreadable transcription reply is a fail, not a reject", func(t *testing.T) {
		curl := &fakeVoiceCurl{ttsOut: wav, sttOut: []byte("<html>bad gateway</html>")}
		p := voice.Prove(context.Background(), voiceDriver(curl.run, nil))
		if p.Status != verify.Fail {
			t.Fatalf("status = %v, want fail (detail %q)", p.Status, p.Detail)
		}
		if !strings.Contains(p.Detail, "villa-stt answered with an error") {
			t.Errorf("detail = %q, want it to name villa-stt", p.Detail)
		}
	})
}

// TestVoiceInstallProof: install has two verdicts. A reject refuses the install as a
// fail does, because the operator opted in, the units were just started, and a pair
// that cannot be reached after the bounded cold start is a broken install.
func TestVoiceInstallProof(t *testing.T) {
	for _, tc := range []struct {
		in   verify.Status
		want preflight.Status
	}{
		{verify.Pass, preflight.StatusPass},
		{verify.Fail, preflight.StatusFail},
		{verify.Reject, preflight.StatusFail},
	} {
		got := voiceInstallProof(verify.Proof{Status: tc.in, Detail: "d"})
		if got.Status != tc.want || got.Detail != "d" {
			t.Errorf("voiceInstallProof(%v) = %+v, want status %v with the detail kept", tc.in, got, tc.want)
		}
	}
}

// TestVoiceProofTargetIsWhisperOnTheSTTRuntime: the placement fold reads villa-stt's
// own journal, measures the GTT floor against the whisper model file, and uses the
// markers of the runtime villa-stt runs on, which the inference seam names. The
// deadline outlasts the round trip's own retries (ten 183 s attempts).
func TestVoiceProofTargetIsWhisperOnTheSTTRuntime(t *testing.T) {
	tgt := voiceProofTarget()
	if tgt.Service != "villa-stt.service" || tgt.ModelFile != "ggml-large-v3-turbo.bin" || tgt.WeightBytes != 1624555275 {
		t.Errorf("target = %q %q %d, want villa-stt.service ggml-large-v3-turbo.bin 1624555275", tgt.Service, tgt.ModelFile, tgt.WeightBytes)
	}
	if tgt.Markers != inference.STTResidencyMarkers() {
		t.Errorf("Markers = %+v, want the STT runtime's markers", tgt.Markers)
	}
	if tgt.ReadyTimeout < 1830*time.Second {
		t.Errorf("ReadyTimeout = %v, want at least the round trip's 30m30s", tgt.ReadyTimeout)
	}
}

// TestVoiceProofTimeoutCoversTheWorstCase: the deadline must outlast the round trip's
// own worst case (every attempt's speak succeeds and its transcribe runs to its limit,
// with the waits between attempts) plus the helper startup each leg pays, or a slow
// proof that would still finish is cut off as a Reject (#350). The leg limits are the
// curl arguments' own, not a second copy.
func TestVoiceProofTimeoutCoversTheWorstCase(t *testing.T) {
	const worstCase = 10*(180*time.Second) + 9*3*time.Second
	if worstCase != 1827*time.Second {
		t.Fatalf("worst case = %v, the arithmetic in the comment is 1827s", worstCase)
	}
	if voice.Attempts != 10 || voiceRetryDelay != 3*time.Second {
		t.Fatalf("Attempts=%d retry=%v, the worst case above assumes 10 and 3s", voice.Attempts, voiceRetryDelay)
	}
	if voiceLegStartup <= 0 {
		t.Errorf("voiceLegStartup = %v, want a positive per-leg allowance", voiceLegStartup)
	}
	if want := worstCase + 2*voice.Attempts*voiceLegStartup; voiceProofTimeout != want {
		t.Errorf("voiceProofTimeout = %v, want worst case + 20 legs of startup = %v", voiceProofTimeout, want)
	}
	if voiceProofTimeout <= worstCase {
		t.Errorf("voiceProofTimeout = %v leaves no margin over the worst case %v", voiceProofTimeout, worstCase)
	}
	if voiceProofTarget().ReadyTimeout != voiceProofTimeout {
		t.Errorf("the residency target's ReadyTimeout = %v, want voiceProofTimeout", voiceProofTarget().ReadyTimeout)
	}

	curl := &fakeVoiceCurl{ttsOut: []byte("RIFF....WAVEfmt "), sttOut: []byte(`{"text":"x"}`)}
	voice.Prove(context.Background(), voiceDriver(curl.run, nil))
	if len(curl.calls) != 2 {
		t.Fatalf("want one speak and one transcribe, got %d calls", len(curl.calls))
	}
	if got := argAfter(curl.calls[0].args, "--max-time"); got != "60" {
		t.Errorf("speak --max-time = %q, want 60", got)
	}
	if got := argAfter(curl.calls[1].args, "--max-time"); got != "120" {
		t.Errorf("transcribe --max-time = %q, want 120", got)
	}
}
