package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/benchstore"
	"github.com/MatrixMagician/VillaStraylight/internal/eval"
	"github.com/MatrixMagician/VillaStraylight/internal/evalstore"
)

// benchFixtureLines is a bench-reports.jsonl with a v1 line, a corrupt line, an
// ab report and v2 single reports on two kernels.
func benchFixtureLines() []byte {
	side := func(backend string, pp, tg float64) *benchstore.SavedSide {
		return &benchstore.SavedSide{Backend: backend, PromptPerSec: pp, PredictedPerSec: tg, Kept: 3}
	}
	reports := []benchstore.SavedReport{
		{CapturedAt: "2026-11-01T10:00:00Z", Mode: "single", Single: side("rocm", 900, 40),
			Fingerprint: benchstore.Fingerprint{Model: "qwen-a", Quant: "Q4_K_M", Backend: "rocm", KernelVersion: "6.18.4"}},
		{CapturedAt: "2026-11-02T10:00:00Z", Mode: "single", Single: side("rocm", 950, 42), Fingerprint: benchstore.Fingerprint{
			Model: "qwen-a", Quant: "Q4_K_M", Backend: "rocm", KernelVersion: "6.19.1", Speculation: "ngram"}},
		{CapturedAt: "2026-11-03T10:00:00Z", Mode: "ab", VoidExhausted: true,
			AB:          &benchstore.SavedAB{From: "rocm", To: "rocm-7.2.4", A: *side("rocm", 1, 1), B: *side("rocm-7.2.4", 700, 30)},
			Fingerprint: benchstore.Fingerprint{Model: "qwen-b", Quant: "Q8_0", Backend: "rocm-7.2.4", KernelVersion: "6.19.1"}},
	}
	var buf bytes.Buffer
	for _, r := range reports {
		line, _ := benchstore.Marshal(benchstore.NewSavedReport(r))
		buf.Write(line)
		if r.Mode == "single" && r.CapturedAt == "2026-11-01T10:00:00Z" {
			buf.WriteString("not json\n")
		}
	}
	return buf.Bytes()
}

func evalFixtureDoc(t *testing.T) []byte {
	t.Helper()
	mk := func(model string, statuses ...eval.CaseStatus) eval.Baseline {
		b := eval.Baseline{Key: eval.Key{Model: model, Quant: "Q4_K_M", SuiteVersion: 2},
			Provenance: eval.Provenance{Backend: "rocm"}}
		for _, s := range statuses {
			b.Results = append(b.Results, eval.Result{CaseID: "c", Status: s})
		}
		return b
	}
	mem := &evalStoreMem{}
	for _, b := range []eval.Baseline{
		mk("qwen-a", eval.Passed, eval.Passed, eval.Skipped),
		mk("qwen-b", eval.Passed, eval.Failed, eval.Unconducted),
	} {
		if _, err := evalstore.Put(mem.deps(), b); err != nil {
			t.Fatal(err)
		}
	}
	return mem.data
}

func fixtureBenchView(t *testing.T) []byte {
	t.Helper()
	view := projectBench(
		benchstore.Deps{ReadAll: func() ([]byte, error) { return benchFixtureLines(), nil }},
		evalstore.Deps{ReadAll: func() ([]byte, error) { return evalFixtureDoc(t), nil }},
		2)
	out, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

// TestDashboardBenchGolden freezes the /api/bench body projected from fixture
// stores: the last N reports newest first with their kernel, and every eval
// baseline with its verdict. Run with -update to regenerate.
func TestDashboardBenchGolden(t *testing.T) {
	got := fixtureBenchView(t)
	golden := filepath.Join("testdata", "dashboard_bench.golden.json")
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run with -update to create): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("bench view drifted from %s:\n--- got ---\n%s\n--- want ---\n%s", golden, got, want)
	}
}

// TestProjectBenchAbsentStoresAreEmpty guards the empty state: no store on disk
// projects to empty lists, and an unreadable store does too rather than failing
// the panel.
func TestProjectBenchAbsentStoresAreEmpty(t *testing.T) {
	absent := projectBench(
		benchstore.Deps{ReadAll: func() ([]byte, error) { return nil, nil }},
		evalstore.Deps{ReadAll: func() ([]byte, error) { return nil, nil }}, 10)
	if len(absent.Reports) != 0 || len(absent.Evals) != 0 {
		t.Fatalf("absent stores = %+v, want empty", absent)
	}
	var zero benchstore.Deps
	if v := projectBench(zero, evalstore.Deps{}, 10); len(v.Reports) != 0 || len(v.Evals) != 0 {
		t.Fatalf("unwired stores = %+v, want empty", v)
	}
}

// TestEvalRowNeverPassesAnUnconductedCase guards honesty-by-construction: a baseline
// with a case that got no reply was not fully graded, so the panel must not call it
// a pass. A failure still outranks it.
func TestEvalRowNeverPassesAnUnconductedCase(t *testing.T) {
	mk := func(statuses ...eval.CaseStatus) eval.Baseline {
		var b eval.Baseline
		for _, s := range statuses {
			b.Results = append(b.Results, eval.Result{CaseID: "c", Status: s})
		}
		return b
	}
	for _, tc := range []struct {
		name     string
		statuses []eval.CaseStatus
		want     string
	}{
		{"all passed", []eval.CaseStatus{eval.Passed, eval.Skipped}, "pass"},
		{"one unconducted", []eval.CaseStatus{eval.Passed, eval.Unconducted}, "incomplete"},
		{"failed outranks unconducted", []eval.CaseStatus{eval.Failed, eval.Unconducted}, "fail"},
	} {
		if got := evalRow(mk(tc.statuses...)).Verdict; got != tc.want {
			t.Errorf("%s: verdict %q, want %q", tc.name, got, tc.want)
		}
	}
}
