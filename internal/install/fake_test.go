package install

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/MatrixMagician/VillaStraylight/internal/catalog"
	"github.com/MatrixMagician/VillaStraylight/internal/config"
	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/preflight"
	"github.com/MatrixMagician/VillaStraylight/internal/recommend"
	"github.com/MatrixMagician/VillaStraylight/internal/subsystem"
)

// fake_test.go is the one test double for Deps: every flow test drives Run through
// it. It records the ORDER of every host-touching call so a test can assert the
// sequence, not merely the counts, and it controls every verdict the flow reads.

// The exit-code contract, restated here so a test reads as the operator sees it.
const (
	exitPass    = 0
	exitWarn    = 2
	exitBlocked = 1
)

type fakeDeps struct {
	*Deps

	writeCalls   int
	reloadCalls  int
	startCalls   int
	restartCalls int
	restartOrder []string
	lingerCalls  int
	seboolCalls  int
	pollCalls    int
	pullCalls    int
	saveCalls    int
	wizardCalls  int
	startOrder   []string
	// callOrder records every effect, in order: ensureModel, start:<svc>,
	// dashWrite, enable:<svc>, stop:<svc>, removeUnit:<name>, removeConfig, …
	callOrder  []string
	downloaded bool
	savedCfg   config.VillaConfig
	// pickReservations is what the last Pick was asked to reserve.
	pickReservations []recommend.Reservation

	dashWriteCalls  int
	dashEnableCalls int
	dashEnabled     []string
	dashDisabled    []string
	enableErr       error
	dashBinaryPath  string
	// diskUnit is the on-disk dashboard unit; nil reads as absent (first install).
	// Every write and removal of that unit lands here, so a test reads it back
	// like the host would.
	diskUnit []byte

	persistedConfig   *config.VillaConfig
	configLoadErr     error
	activeState       string
	priorUnits        map[string]string
	priorConfigExists bool
	stopOrder         []string
	// restartErrFor fails Restart for the named services.
	restartErrFor map[string]error
	removedUnits  []string
	configRemoved bool
	stopErr       error
	removeUnitErr error

	memoryEnabled      bool
	embedPresent       bool
	embedEnsureCalls   int
	embedPresentCalls  int
	rerankPresent      bool
	rerankEnsureCalls  int
	rerankPresentCalls int
	memoryProofCalls   int
	memoryProofCfg     config.VillaConfig
	memoryProofStatus  preflight.Status
	memoryProofDetail  string

	webSearchEnabled      bool
	searxngSettingsCalls  int
	searxngSecretEnvCalls int
	searxngProofCalls     int
	searxngProofStatus    preflight.Status
	searxngProofDetail    string
	websafeSecretEnvCalls int

	inferenceSecretEnvCalls int
	inferenceSecretEnvName  string
	inferenceSecretEnvText  string

	// serviceImageMissing names the subsystems whose villa-built image is not on
	// the host; serviceBuilds records each build and whether the render had
	// already run when it happened.
	serviceImageMissing map[subsystem.Kind]bool
	serviceBuildErr     error
	serviceBuilds       []subsystem.Kind
	builtAfterRender    bool

	imageEnabled      bool
	imageModel        string
	imagePresent      bool
	imagePresentCalls int
	imageEnsureCalls  int
	imageProofCalls   int
	imageProofStatus  preflight.Status
	imageProofDetail  string
	chatProofCalls    int
	chatProofStatus   preflight.Status
	chatProofDetail   string

	agentEnabled         bool
	agentCat             catalog.Catalog
	agentCatOK           bool
	coderPresent         bool
	coderEnsureCalls     int
	coderPresentCalls    int
	binaryInstallCalls   int
	renderCrushCalls     int
	agentProofCalls      int
	agentProofStatus     preflight.Status
	agentProofDetail     string
	renderedAgentEnabled bool
	renderedCfg          config.VillaConfig
	renderedSet          bool
	agentChecksCalls     int
	agentChecks          []preflight.CheckResult

	toolServerEnabled bool
	toolEnvNames      []string
	scopeWrites       int
	toolProofCalls    int
	toolProofStatus   preflight.Status
	toolProofDetail   string

	gatewayEnvNames    []string
	gatewayProofCalls  int
	gatewayProofStatus preflight.Status
	gatewayProofDetail string

	voiceEnabled     bool
	voicePresent     bool
	voiceEnsureCalls int
	voiceProofCalls  int
	voiceProofStatus preflight.Status
	voiceProofDetail string
}

// newFakeDeps builds the default world: a re-install over a running stack whose
// weights are present, every proof passing, memory/web-search/agent off, the flag
// path (no TTY). Tests override the fields or the seams they exercise.
func newFakeDeps(t *testing.T, units []orchestrate.Unit, plan orchestrate.Plan, checks []preflight.CheckResult) *fakeDeps {
	t.Helper()
	f := &fakeDeps{
		activeState:        "active",
		priorConfigExists:  true,
		priorUnits:         map[string]string{},
		downloaded:         true,
		embedPresent:       true,
		memoryProofStatus:  preflight.StatusPass,
		searxngProofStatus: preflight.StatusPass,
		coderPresent:       true,
		agentProofStatus:   preflight.StatusPass,
		agentCatOK:         true,
		voicePresent:       true,
		voiceProofStatus:   preflight.StatusPass,
		imagePresent:       true,
		toolProofStatus:    preflight.StatusPass,
		gatewayProofStatus: preflight.StatusPass,
		imageProofStatus:   preflight.StatusPass,
		chatProofStatus:    preflight.StatusPass,
		imageProofDetail:   "params 8808.62 MiB on VRAM, 0 B in RAM",
		// A single coder entry whose id matches the default pick's Coder.Model, so an
		// agent-on test resolves a shard without extra setup.
		agentCat: catalog.Catalog{Models: []catalog.Model{
			{ID: "qwen3-coder-30b-a3b", Role: "coder", Shards: []catalog.Shard{
				{Filename: "qwen3-coder-30b-a3b.gguf", SizeBytes: 4096},
			}},
		}},
	}
	d := &Deps{
		Probe: func() detect.HostProfile { return detect.HostProfile{} },
		Pick: func(_ detect.HostProfile, _ recommend.Overrides, res []recommend.Reservation) recommend.Recommendation {
			f.pickReservations = res
			return recommend.Recommendation{
				Model: "qwen3.5-0.8b", Quant: "Q4_K_M", ContextLen: 4096, Backend: "rocm",
				WeightBytes:  1 << 30,
				KVCacheBytes: 1 << 28, HeadroomBytes: 1 << 28, UsableEnvelopeBytes: 8 << 30,
				Fits:  true,
				Coder: recommend.CoderFit{Model: "qwen3-coder-30b-a3b", Quant: "Q4_K_M", AgentCtx: 65536, Fits: true, Residency: "swap"},
			}
		},
		ModelsDir: func() string { return t.TempDir() },
		RunChecks: func(detect.HostProfile, preflight.ResourceReq) []preflight.CheckResult { return checks },
		Render: func(cfg config.VillaConfig) ([]orchestrate.Unit, error) {
			f.renderedCfg = cfg
			f.renderedSet = true
			return units, nil
		},
		Reconcile:   func([]orchestrate.Unit, string) (orchestrate.Plan, error) { return plan, nil },
		UnitDir:     func() (string, error) { return t.TempDir(), nil },
		Username:    func() string { return "tester" },
		Endpoint:    func() string { return "http://127.0.0.1:8080" },
		Interactive: func() bool { return false },
		Consent:     func(string) bool { return false },
		// The flag path by default: stdoutIsTTY=false keeps the wizard gate off.
		StdoutIsTTY: func() bool { return false },
		Wizard: func(context.Context, WizardInput) (WizardResult, error) {
			f.wizardCalls++
			return WizardResult{}, nil
		},
	}
	d.ModelDownloaded = func(recommend.Recommendation) bool { return f.downloaded }
	d.EnsureModel = func(recommend.Recommendation) error {
		f.pullCalls++
		f.callOrder = append(f.callOrder, "ensureModel")
		return nil
	}
	d.SaveConfig = func(c config.VillaConfig) error { f.saveCalls++; f.savedCfg = c; return nil }
	d.WriteUnits = func(orchestrate.Plan, string) error { f.writeCalls++; return nil }
	d.DaemonReload = func() error {
		f.reloadCalls++
		f.callOrder = append(f.callOrder, "reload")
		return nil
	}
	d.Start = func(service string) error {
		f.startCalls++
		f.startOrder = append(f.startOrder, service)
		f.callOrder = append(f.callOrder, "start:"+service)
		return nil
	}
	d.Restart = func(service string) error {
		f.restartCalls++
		f.restartOrder = append(f.restartOrder, service)
		f.callOrder = append(f.callOrder, "restart:"+service)
		return f.restartErrFor[service]
	}
	d.IsActive = func(string) (string, error) { return f.activeState, nil }
	d.Stop = func(service string) error {
		f.stopOrder = append(f.stopOrder, service)
		f.callOrder = append(f.callOrder, "stop:"+service)
		return f.stopErr
	}
	d.ReadUnit = func(_, name string) (string, bool) {
		text, ok := f.priorUnits[name]
		return text, ok
	}
	d.WriteUnit = func(_, name, text string) error {
		f.callOrder = append(f.callOrder, "writeUnit:"+name)
		if name == orchestrate.DashboardServiceName {
			f.diskUnit = []byte(text)
		}
		return nil
	}
	d.RemoveUnit = func(_, name string) error {
		f.removedUnits = append(f.removedUnits, name)
		f.callOrder = append(f.callOrder, "removeUnit:"+name)
		if name == orchestrate.DashboardServiceName {
			f.diskUnit = nil
		}
		return f.removeUnitErr
	}
	d.ConfigExists = func() bool { return f.priorConfigExists }
	d.RemoveConfig = func() error {
		f.configRemoved = true
		f.callOrder = append(f.callOrder, "removeConfig")
		return nil
	}
	d.EnableLinger = func(string) error { f.lingerCalls++; return nil }
	d.Setsebool = func() error { f.seboolCalls++; return nil }
	d.UserUnitDir = func() (string, error) { return t.TempDir(), nil }
	d.WriteDashboardUnit = func(_ string, binaryPath string) error {
		f.dashWriteCalls++
		f.dashBinaryPath = binaryPath
		f.diskUnit = mustRenderDashboardUnit(t, binaryPath)
		f.callOrder = append(f.callOrder, "dashWrite")
		return nil
	}
	d.ResolveBinaryPath = func() (string, error) { return "/opt/villa/bin/villa", nil }
	d.Enable = func(service string) error {
		f.dashEnableCalls++
		f.dashEnabled = append(f.dashEnabled, service)
		f.callOrder = append(f.callOrder, "enable:"+service)
		return f.enableErr
	}
	d.Disable = func(service string) error {
		f.dashDisabled = append(f.dashDisabled, service)
		f.callOrder = append(f.callOrder, "disable:"+service)
		return nil
	}
	d.ReadDashboardUnit = func(string) ([]byte, error) {
		if f.diskUnit == nil {
			return nil, os.ErrNotExist
		}
		return f.diskUnit, nil
	}
	d.PollReady = func(context.Context, string) Proof {
		f.pollCalls++
		return Proof{Status: preflight.StatusPass, Detail: "ready"}
	}
	// The subsystem gates are PART of the persisted config, which is how production
	// reads them, so a test can never describe a world the flow could not observe.
	d.LoadConfig = func() (config.VillaConfig, error) {
		if f.configLoadErr != nil {
			return config.VillaConfig{}, f.configLoadErr
		}
		cfg := config.DefaultVillaConfig()
		if f.persistedConfig != nil {
			cfg = *f.persistedConfig
		}
		cfg.MemoryEnabled = f.memoryEnabled
		cfg.WebSearchEnabled = f.webSearchEnabled
		cfg.AgentEnabled = f.agentEnabled
		cfg.VoiceEnabled = f.voiceEnabled
		cfg.ImageEnabled = f.imageEnabled
		if f.toolServerEnabled {
			cfg.ToolServer = true
		}
		if f.imageModel != "" {
			cfg.ImageModel = f.imageModel
		}
		return cfg, nil
	}
	d.ServiceImageBuilt = func(k subsystem.Kind) bool { return !f.serviceImageMissing[k] }
	d.BuildServiceImage = func(_ context.Context, k subsystem.Kind) error {
		f.serviceBuilds = append(f.serviceBuilds, k)
		f.builtAfterRender = f.builtAfterRender || f.renderedSet
		return f.serviceBuildErr
	}
	d.ImageModelPresent = func(string, catalog.ImageModel) bool {
		f.imagePresentCalls++
		return f.imagePresent
	}
	d.EnsureImageModel = func(string, catalog.ImageModel) error {
		f.imageEnsureCalls++
		f.callOrder = append(f.callOrder, "ensureImageModel")
		return nil
	}
	d.ProveImage = func(context.Context, config.VillaConfig) Proof {
		f.imageProofCalls++
		f.callOrder = append(f.callOrder, "imageProof")
		return Proof{Status: f.imageProofStatus, Detail: f.imageProofDetail}
	}
	d.ProveChat = func(context.Context, config.VillaConfig) Proof {
		f.chatProofCalls++
		f.callOrder = append(f.callOrder, "chatProof")
		return Proof{Status: f.chatProofStatus, Detail: f.chatProofDetail}
	}
	d.EmbedModelPresent = func(string) bool {
		f.embedPresentCalls++
		return f.embedPresent
	}
	d.EnsureEmbedModel = func(string) error {
		f.embedEnsureCalls++
		f.callOrder = append(f.callOrder, "ensureEmbedModel")
		return nil
	}
	d.RerankModelPresent = func(string) bool {
		f.rerankPresentCalls++
		return f.rerankPresent
	}
	d.EnsureRerankModel = func(string) error {
		f.rerankEnsureCalls++
		f.callOrder = append(f.callOrder, "ensureRerankModel")
		return nil
	}
	d.ProveMemory = func(_ context.Context, cfg config.VillaConfig) Proof {
		f.memoryProofCalls++
		f.memoryProofCfg = cfg
		f.callOrder = append(f.callOrder, "memoryProof")
		return Proof{Status: f.memoryProofStatus, Detail: f.memoryProofDetail}
	}
	d.WriteSearxngSettings = func(string, string) error {
		f.searxngSettingsCalls++
		f.callOrder = append(f.callOrder, "writeSearxngSettings")
		return nil
	}
	d.WriteSearxngSecretEnv = func(string, string) error {
		f.searxngSecretEnvCalls++
		f.callOrder = append(f.callOrder, "writeSearxngSecretEnv")
		return nil
	}
	d.ProveSearch = func(context.Context) Proof {
		f.searxngProofCalls++
		f.callOrder = append(f.callOrder, "searxngProof")
		return Proof{Status: f.searxngProofStatus, Detail: f.searxngProofDetail}
	}
	d.WriteWebsafeSecretEnv = func(string, string) error {
		f.websafeSecretEnvCalls++
		f.callOrder = append(f.callOrder, "writeWebsafeSecretEnv")
		return nil
	}
	d.WriteInferenceSecretEnv = func(name, text string) error {
		f.inferenceSecretEnvCalls++
		f.inferenceSecretEnvName = name
		f.inferenceSecretEnvText = text
		f.callOrder = append(f.callOrder, "writeInferenceSecretEnv")
		return nil
	}
	d.WriteToolEnv = func(name, _ string) error {
		f.toolEnvNames = append(f.toolEnvNames, name)
		f.callOrder = append(f.callOrder, "writeToolEnv:"+name)
		return nil
	}
	d.WriteRecallScope = func() error {
		f.scopeWrites++
		f.callOrder = append(f.callOrder, "writeRecallScope")
		return nil
	}
	d.WriteGatewayEnv = func(name, _ string) error {
		f.gatewayEnvNames = append(f.gatewayEnvNames, name)
		f.callOrder = append(f.callOrder, "writeGatewayEnv:"+name)
		return nil
	}
	d.ProveGateway = func(context.Context, config.VillaConfig) Proof {
		f.gatewayProofCalls++
		f.callOrder = append(f.callOrder, "gatewayProof")
		return Proof{Status: f.gatewayProofStatus, Detail: f.gatewayProofDetail}
	}
	d.ProveToolServer = func(context.Context, config.VillaConfig) Proof {
		f.toolProofCalls++
		f.callOrder = append(f.callOrder, "toolProof")
		return Proof{Status: f.toolProofStatus, Detail: f.toolProofDetail}
	}
	d.AgentCatalog = func() (catalog.Catalog, bool) { return f.agentCat, f.agentCatOK }
	d.CoderModelPresent = func(string, catalog.Shard) bool {
		f.coderPresentCalls++
		return f.coderPresent
	}
	d.EnsureCoderModel = func(string, catalog.Shard) error {
		f.coderEnsureCalls++
		f.callOrder = append(f.callOrder, "ensureCoderModel")
		return nil
	}
	d.InstallAgentBinary = func(context.Context) (string, error) {
		f.binaryInstallCalls++
		f.callOrder = append(f.callOrder, "installAgentBinary")
		return "/tmp/villa/bin/crush", nil
	}
	d.RenderCrushConfig = func(cfg config.VillaConfig) error {
		f.renderCrushCalls++
		f.renderedAgentEnabled = cfg.AgentEnabled
		f.callOrder = append(f.callOrder, "renderCrushConfig")
		return nil
	}
	d.ProveAgent = func(context.Context) Proof {
		f.agentProofCalls++
		f.callOrder = append(f.callOrder, "agentProof")
		return Proof{Status: f.agentProofStatus, Detail: f.agentProofDetail}
	}
	d.RunAgentChecks = func(detect.HostProfile, recommend.Recommendation) []preflight.CheckResult {
		f.agentChecksCalls++
		f.callOrder = append(f.callOrder, "runAgentChecks")
		return f.agentChecks
	}
	d.VoiceModelPresent = func(string) bool { return f.voicePresent }
	d.EnsureVoiceModel = func(string) error {
		f.voiceEnsureCalls++
		f.callOrder = append(f.callOrder, "ensureVoiceModel")
		return nil
	}
	d.ProveVoice = func(context.Context) Proof {
		f.voiceProofCalls++
		f.callOrder = append(f.callOrder, "voiceProof")
		return Proof{Status: f.voiceProofStatus, Detail: f.voiceProofDetail}
	}
	f.Deps = d
	return f
}

// run drives the flow with narration captured, returning the exit code and the
// two streams. Most tests want exactly this; runResult returns the Result too.
func (f *fakeDeps) run(opts Opts) (int, *bytes.Buffer, *bytes.Buffer) {
	res, out, errOut := f.runResult(opts)
	return res.Outcome.ExitCode(), out, errOut
}

func (f *fakeDeps) runResult(opts Opts) (Result, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	d := *f.Deps
	d.Emit = func(l Line) {
		if l.Stderr {
			errOut.WriteString(l.Text)
			return
		}
		out.WriteString(l.Text)
	}
	return Run(context.Background(), d, opts), &out, &errOut
}

func passChecks() []preflight.CheckResult {
	return []preflight.CheckResult{
		{ID: "PRE-01", Tier: preflight.TierBlock, Status: preflight.StatusPass},
		{ID: "PRE-05", Tier: preflight.TierBlock, Status: preflight.StatusPass},
	}
}

// mustRenderDashboardUnit renders the dashboard unit through the SAME pure renderer
// the flow compares with, so a test can pre-seed diskUnit with bytes that exactly
// match what install would write.
func mustRenderDashboardUnit(t *testing.T, binPath string) []byte {
	t.Helper()
	body, err := orchestrate.RenderDashboardUnit(binPath)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return []byte(body)
}

// The service names the flow starts, as the tests name them.
var (
	installServiceName   = DefaultUnits().Inference
	openWebUIServiceName = DefaultUnits().ChatUI
	qdrantServiceName    = DefaultUnits().Qdrant
	embedServiceName     = DefaultUnits().Embed
	searxngServiceName   = DefaultUnits().Searxng
	websafeServiceName   = DefaultUnits().Websafe
	sttServiceName       = DefaultUnits().Stt
	ttsServiceName       = DefaultUnits().Tts
)
