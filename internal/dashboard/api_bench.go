package dashboard

// api_bench.go is the Benchmarks panel's read-model and handler. Like the pins
// panel it folds an injected seam: the projection from bench-reports.jsonl and
// eval-baselines.json happens in cmd/villa, so this package imports no store. The
// route is read-only; running a bench stays a CLI action.

import "net/http"

// BenchView is the Benchmarks read-model: the most recent bench reports and the
// recorded eval baselines. Both slices are always non-nil on the wire, so an absent
// store is an empty panel and not an error.
type BenchView struct {
	Reports []BenchRow `json:"reports"`
	Evals   []EvalRow  `json:"evals"`
}

// BenchRow is one saved bench report narrowed to what the panel shows. Kernel is
// carried on every row so numbers from different kernels are never compared
// silently. pp and tg stay separate figures; there is no blended rate.
type BenchRow struct {
	CapturedAt  string  `json:"captured_at"`
	Model       string  `json:"model"`
	Quant       string  `json:"quant"`
	Backend     string  `json:"backend"`
	Speculation string  `json:"speculation"`
	PP          float64 `json:"pp"`
	TG          float64 `json:"tg"`
	Kernel      string  `json:"kernel"`
	Void        bool    `json:"void"`
}

// EvalRow is one eval baseline with its verdict: "pass" when no case failed,
// "fail" otherwise. The counts are the baseline's own case outcomes.
type EvalRow struct {
	Model        string `json:"model"`
	Quant        string `json:"quant"`
	SuiteVersion int    `json:"suite_version"`
	Backend      string `json:"backend"`
	Verdict      string `json:"verdict"`
	Passed       int    `json:"passed"`
	Failed       int    `json:"failed"`
	Unconducted  int    `json:"unconducted"`
	Skipped      int    `json:"skipped"`
}

// handleBench serves GET /api/bench by folding the injected Bench seam.
func (s *Server) handleBench(w http.ResponseWriter, _ *http.Request) {
	v := s.bench()
	if v.Reports == nil {
		v.Reports = []BenchRow{}
	}
	if v.Evals == nil {
		v.Evals = []EvalRow{}
	}
	writeJSON(w, http.StatusOK, v)
}
