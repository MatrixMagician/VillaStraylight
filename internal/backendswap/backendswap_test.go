package backendswap

import (
	"context"

	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/prove"
	"github.com/MatrixMagician/VillaStraylight/internal/stackapply"
	"github.com/MatrixMagician/VillaStraylight/internal/stacklock"
)

// The transaction's ordering, restart set and rollback are asserted once, on the
// frame (internal/stackapply/transact_test.go). These tests cover what the two
// verbs decide inside it: the no-op, the guards, and the config they write.

// swapFake is a no-host frame plus the verbs' guards. Its zero knobs are a clean
// cutover of a running villa-llama.
type swapFake struct {
	cfg         config.VillaConfig
	fitOK       bool
	fitReason   string
	fitSaw      config.VillaConfig
	captured    bool
	saved       []config.VillaConfig
	proved      []string
	proveStatus string
	units       map[string]string // the prior units Capture returns
	restored    map[string]string
	restarted   []string
}

func newFake(cfg config.VillaConfig) *swapFake {
	return &swapFake{cfg: cfg, fitOK: true,
		units: map[string]string{"villa-llama.container": "PRIOR-LLAMA"}}
}

func (f *swapFake) deps() Deps {
	return Deps{
		Tx: stackapply.TxDeps{
			Lock:       func() (*stacklock.Lock, error) { return nil, nil },
			LoadConfig: func() (config.VillaConfig, error) { return f.cfg, nil },
			SaveConfig: func(c config.VillaConfig) error { f.saved = append(f.saved, c); return nil },
			Capture: func(config.VillaConfig) (map[string]string, error) {
				f.captured = true
				return f.units, nil
			},
			Apply: func(config.VillaConfig) (stackapply.Applied, error) {
				var applied stackapply.Applied
				for name := range f.units {
					applied.Changed = append(applied.Changed, orchestrate.Unit{Name: name})
				}
				return applied, nil
			},
			Restore:      func(m map[string]string) error { f.restored = m; return nil },
			DaemonReload: func() error { return nil },
			IsActive:     func(string) (string, error) { return "active", nil },
			Restart:      func(svc string) error { f.restarted = append(f.restarted, svc); return nil },
			Prove: func(_ context.Context, backend string) prove.Verdict {
				f.proved = append(f.proved, backend)
				if f.proveStatus != "" {
					return prove.Verdict{Status: f.proveStatus, Detail: "not resident"}
				}
				return prove.Verdict{Status: prove.StatusPass}
			},
			Service: "villa-llama.service",
		},
		FitsModel: func(c config.VillaConfig) (bool, string) {
			f.fitSaw = c
			return f.fitOK, f.fitReason
		},
	}
}

func preserved() config.VillaConfig {
	return config.VillaConfig{Model: "preserved-model", Backend: "rocm"}
}
