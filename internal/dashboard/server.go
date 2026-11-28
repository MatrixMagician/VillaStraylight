// Package dashboard is the VillaStraylight control dashboard backend (Phase-5
// a loopback-only HTTP server that serves a read-model JSON
// API by folding the SHARED internal/status core (never a fork) plus an embedded
// no-build single-page UI.
//
// The server binds 127.0.0.1 explicitly via net.JoinHostPort (Pitfall 6 /,
// — never ":8888" / "0.0.0.0". The /api routes are read-only GETs in this
// slice; the single future mutation (POST /api/models/switch, Plan 04) is guarded by
// construction by the requireSameOrigin guard wrapping the /api mux.
package dashboard

import (
	"context"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"github.com/MatrixMagician/VillaStraylight/internal/detect"
	"github.com/MatrixMagician/VillaStraylight/internal/metrics"
	"github.com/MatrixMagician/VillaStraylight/internal/modelswap"
	"github.com/MatrixMagician/VillaStraylight/internal/status"
	"github.com/MatrixMagician/VillaStraylight/internal/taskrun"
	"github.com/MatrixMagician/VillaStraylight/internal/usage"
)

// defaultDashboardAddr is the loopback default applied when Config.DashboardAddr is
// empty, so an unset bind address can never accidentally become the all-interfaces
// empty host (Pitfall 6).
const defaultDashboardAddr = "127.0.0.1"

// Server read deadlines. readHeaderTimeout bounds how long a connected peer may
// take to send its request headers, which is the slowloris window; idleTimeout
// bounds how long an idle keep-alive connection is held afterwards.
//
// Both are generous by web standards because every legitimate client here is on
// loopback (the browser on this machine): the values need only be short enough to
// reclaim a stalled connection, not to tune throughput.
const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 120 * time.Second
)

// shutdownGrace is how long in-flight requests get to finish after a stop signal
// before the server closes anyway. It is well inside systemd's default 90s
// TimeoutStopSec, so a stop never escalates to SIGKILL.
const shutdownGrace = 5 * time.Second

// Config is the composed input NewServer needs: the SHARED status read-model seam
// (the same status.Deps the CLI wires), the chat link target port, and the
// loopback bind address/port.
type Config struct {
	// StatusDeps is the injected status read-model seam. handleStatus folds
	// status.Run(StatusDeps) — the SAME core villa status uses.
	StatusDeps status.Deps
	// ChatPort is the Open WebUI host port the header chat link targets,
	// read from config, never hard-coded.
	ChatPort int
	// DashboardAddr is the loopback bind address (default 127.0.0.1).
	DashboardAddr string
	// DashboardPort is the host port the dashboard listens on (default 8888).
	DashboardPort int

	// --- Performance seams ---------------------------------------
	// These are injected func fields (the project's collector seam pattern) so
	// api_test stubs the metrics scrape without a live llama-server. When nil, the
	// live wiring fills them in liveDashboardDeps (scraping the inference endpoint).

	// Metrics scrapes llama-server /metrics into a PerfSnapshot; the bool is the
	// typed-Unknown availability flag (false on a 404/transport error).
	Metrics func() (metrics.PerfSnapshot, bool)
	// Slots scrapes llama-server /slots into the narrow []Slot view (bool=available).
	Slots func() ([]metrics.Slot, bool)

	// Units lists the inference units on the Models rail, the primary first, with
	// each unit's own per-model reads (#460). nil renders an empty rail. It is called
	// once per /api/metrics request, so the live wiring answers from the config as it
	// is now.
	Units func() []Unit

	// --- GPU & Memory seams --------------------------------------
	// Memory-first headline + best-effort busy%, each a typed value so the panel
	// degrades to "unavailable" rather than a fabricated number.

	// MemUsed is the unified-memory (GTT) bytes currently in use (the headline used).
	MemUsed func() detect.Bytes
	// MemEnvelope is the usable unified-memory ceiling (the headline total/envelope).
	MemEnvelope func() detect.Bytes
	// GPUBusy is the best-effort iGPU utilization 0..100 (typed-Unknown when absent).
	GPUBusy func() detect.Int
	// GPUHwmon is the best-effort amdgpu hwmon sample (temp, power, clock); each
	// field is typed-Unknown when its file is absent or unparseable.
	GPUHwmon func() detect.GPUHwmonReading

	// --- Models seam ---------------------------------------------
	// Models lists the full catalog marked loaded/on-disk/catalog-only with a per-row
	// Fits flag + fit-detail (the SHARED fit-math, not re-implemented here). The bool is
	// the availability flag (false on a catalog-load failure → empty list / "No models in
	// catalog"). The live wiring (cmd/villa) composes runModelList's shape + recommend.Pick.
	Models func() ([]ModelView, bool)

	// SwapDeps is the SHARED modelswap.Deps the POST /api/models/switch handler folds:
	// handleSwitch calls modelswap.Run(SwapDeps, id) VERBATIM — the SAME guarded
	// resolve→fit→pull→save→regenerate→restart path `villa model swap` uses.
	// The live wiring (cmd/villa liveSwapDeps) stays in cmd; the dashboard adds zero swap
	// logic. A zero value yields an always-refuse swap (no resolver) so a mis-wired Server
	// never silently fires a swap.
	SwapDeps modelswap.Deps

	// ResidentAdd and ResidentRemove are the SHARED code `villa model resident add|rm`
	// runs (#466), bound in cmd/villa; the handlers hold the stack lock around them
	// and add no admission or busy logic. nil → the resident routes answer 503.
	// ResidentRemove's force stops a unit that is mid-request.
	ResidentAdd    func(id string) ResidentResult
	ResidentRemove func(id string, force bool) ResidentResult

	// --- Cumulative usage writer seams -------------------
	// The dashboard's /api/metrics scrape path is the SOLE, usageMu-guarded writer of
	// usage.json: on each scrape it folds the _total counters + the configured
	// model into the store and atomically writes. These func fields are the injected
	// store/identity seams so api_test exercises the fold+write off-hardware; the live
	// wiring (liveDashboardDeps) fills them with usage.Load / usage.WriteFileAtomic over
	// usage.Path and cfg.Model. When nil, NewServer defaults each to an honest
	// no-op so a partially-wired Server never writes and never panics.

	// ReadUsage loads the persisted store (the fold's prior). nil → empty usage.Totals.
	ReadUsage func() usage.Totals
	// WriteUsage atomically writes the folded store. nil → a no-op (never writes).
	WriteUsage func(usage.Totals) error
	// ModelID returns the configured model id (cfg.Model) used as the per-model fold key;
	// it is read INSIDE the usageMu critical section so the key cannot drift mid-write
	// (Pitfall 2). nil → "" (Fold then keys an empty-id entry — honest no-op).
	ModelID func() string

	// CounterSample scrapes the two monotonic _total counters (the fold's source) from
	// the SAME loopback endpoint already scraped for live tok/s — no new outbound.
	// nil → a typed-Unknown (unavailable) sample, so no counter folds.
	CounterSample func() (metrics.CounterSample, bool)

	// Tasks is the workspace agent's runner (api_tasks.go). nil means the
	// workspace agent is not enabled and every task route answers 503.
	Tasks *taskrun.Runner
	// TasksOn answers whether the workspace agent is enabled NOW. The service
	// outlives every config edit, so each task request asks it (one config load
	// per request) instead of trusting the answer startup got (#418). nil means
	// the runner's presence is the whole gate.
	TasksOn func() bool
	// ResearchOn answers whether web search is enabled NOW, per request like
	// TasksOn. A research task needs the runner and web search, not the workspace
	// agent (ADR-0045). nil means research follows the runner's presence alone.
	ResearchOn func() bool

	// --- Update·Pins & Journal seams ------------------------------
	// Both are injected func fields in the same collector-seam pattern as
	// Metrics/Models above; the live wiring (cmd/villa liveDashboardDeps) does the
	// I/O (pinstate.Load, JournalTail) and the fold, so this package stays free of
	// pinresolve/pinstate and of os/exec.

	// Pins resolves the compiled-in vetted table against this host's recorded
	// effective pins. nil → an empty view (the panel renders unavailable).
	Pins func() PinsView
	// Journal tails the villa units' rootless user journal. nil → an unavailable
	// view.
	Journal func() JournalView

	// Doctor runs doctor.Aggregate over poll-safe seams (api_doctor.go) and projects
	// the report to the Needs attention view. The server caches its answer for
	// doctorTTL. nil → an unavailable view.
	Doctor func() DoctorView
	// Bench projects the bench-report and eval-baseline stores for the Benchmarks
	// panel. nil → an empty view (the panel renders its empty state).
	Bench func() BenchView
}

// Server holds the composed dashboard configuration and exposes the HTTP handler and
// the loopback bind address. It performs no I/O until ListenAndServe.
type Server struct {
	statusDeps    status.Deps
	chatPort      int
	dashboardAddr string
	port          int
	router        http.Handler
	assets        fs.FS
	shell         *template.Template

	// Performance + GPU collector seams (Plan 03). Filled from Config; defaulted to
	// always-unavailable no-ops when Config leaves them nil, so a partially-wired
	// Server still degrades honestly (every panel → "unavailable") rather than panicking.
	scrapeMetrics func() (metrics.PerfSnapshot, bool)
	scrapeSlots   func() ([]metrics.Slot, bool)
	units         func() []Unit
	memUsed       func() detect.Bytes
	memEnvelope   func() detect.Bytes
	gpuBusy       func() detect.Int
	gpuHwmon      func() detect.GPUHwmonReading

	// Models seam (Plan 04). Defaulted to an always-unavailable empty list when Config
	// leaves it nil, so a partially-wired Server renders the "No models in catalog"
	// empty state honestly rather than nil-panicking.
	listModels func() ([]ModelView, bool)

	// swapDeps is the SHARED modelswap.Deps handleSwitch folds (Plan 04 mutation).
	swapDeps modelswap.Deps

	// residentAdd and residentRemove are Config.ResidentAdd / ResidentRemove.
	residentAdd    func(id string) ResidentResult
	residentRemove func(id string, force bool) ResidentResult

	// swapMu serializes POST /api/models/switch so two near-simultaneous swaps can never
	// interleave the non-atomic modelswap.Run read-modify-write (LoadConfig → SaveConfig →
	// ReconcileAndWrite → Restart) and corrupt the config↔units source-of-truth invariant
	// handleSwitch holds it via TryLock and refuses a concurrent switch with 409.
	swapMu sync.Mutex

	// Cumulative-usage writer seams. Filled from Config; defaulted to
	// honest no-ops when Config leaves them nil so a partially-wired Server never writes
	// usage.json and never nil-panics in handleMetrics.
	readUsage     func() usage.Totals
	writeUsage    func(usage.Totals) error
	modelID       func() string
	counterSample func() (metrics.CounterSample, bool)

	// tasks is the workspace agent's runner; nil when not enabled (Config.Tasks).
	tasks *taskrun.Runner
	// tasksOn is Config.TasksOn.
	tasksOn func() bool
	// researchOn is Config.ResearchOn.
	researchOn func() bool

	// pins and journal are the Update·Pins / Journal collector seams (Config.Pins,
	// Config.Journal), defaulted below when Config leaves them nil.
	pins    func() PinsView
	journal func() JournalView
	bench   func() BenchView

	// doctor is Config.Doctor behind doctorCache (api_doctor.go).
	doctor      func() DoctorView
	doctorCache doctorCache

	// usageMu serializes the whole read-modify-write of usage.json in handleMetrics so two
	// concurrent /api/metrics scrapes can never interleave the non-atomic
	// ReadUsage → Fold → WriteUsage and tear the store. It is a sibling to swapMu
	// (a dedicated mutex, not shared) so a usage fold never blocks a model switch and vice
	// versa. The model identity (modelID) is captured INSIDE this section so the per-model
	// fold key cannot drift if config changes mid-write (Pitfall 2). Unlike
	// swapMu's TryLock-then-409 (a swap may be safely refused), the usage write uses
	// Lock/defer-Unlock: a scrape's fold must NOT be silently skipped under contention.
	//
	// PRECONDITION: usageMu serializes writes WITHIN A SINGLE dashboard
	// PROCESS only. The "sole writer" guarantee is enforced by the deployment
	// invariant that exactly ONE villa-dashboard.service instance runs — there is NO
	// cross-process lock on usage.json. A second concurrent writer process (a stray manual
	// `villa dashboard` alongside the service, or two service instances) would each hold
	// its own usageMu, both read the same prior, both Fold, and both atomically rename:
	// the file is never torn, but the second writer's prior is stale, so the first writer's
	// delta is silently lost (classic lost-update → undercount, the safe direction). Running
	// a second writer process is therefore unsupported.
	usageMu sync.Mutex
}

// isLoopbackAddr reports whether a configured DashboardAddr denotes the loopback
// interface — the only bind the dashboard's posture permits. An empty value is
// the caller's signal to apply defaultDashboardAddr and is treated as loopback.
func isLoopbackAddr(addr string) bool {
	switch addr {
	case "", "127.0.0.1", "::1", "localhost":
		return true
	default:
		return false
	}
}

// NewServer constructs a Server from Config, defaulting the bind address to loopback
// when unset and building the router (route table + same-origin guard + embedded
// UI). It never binds until ListenAndServe is called. A non-empty, non-loopback
// DashboardAddr (e.g. "0.0.0.0") is REFUSED with an error so the loopback
// posture is enforced by construction, not merely by the empty-string default:
// a tampered config can never make the dashboard bind all interfaces.
func NewServer(cfg Config) (*Server, error) {
	if !isLoopbackAddr(cfg.DashboardAddr) {
		return nil, fmt.Errorf("dashboard: refusing non-loopback bind address %q (only 127.0.0.1, ::1, localhost, or empty are allowed)", cfg.DashboardAddr)
	}
	addr := cfg.DashboardAddr
	if addr == "" {
		addr = defaultDashboardAddr
	}
	s := &Server{
		statusDeps:    cfg.StatusDeps,
		chatPort:      cfg.ChatPort,
		dashboardAddr: addr,
		port:          cfg.DashboardPort,
		scrapeMetrics: cfg.Metrics,
		scrapeSlots:   cfg.Slots,
		units:         cfg.Units,
		memUsed:       cfg.MemUsed,
		memEnvelope:   cfg.MemEnvelope,
		gpuBusy:       cfg.GPUBusy,
		gpuHwmon:      cfg.GPUHwmon,
		listModels:    cfg.Models,
		swapDeps:      cfg.SwapDeps,

		residentAdd:    cfg.ResidentAdd,
		residentRemove: cfg.ResidentRemove,
		readUsage:      cfg.ReadUsage,
		writeUsage:     cfg.WriteUsage,
		modelID:        cfg.ModelID,
		counterSample:  cfg.CounterSample,
		tasks:          cfg.Tasks,
		tasksOn:        cfg.TasksOn,
		researchOn:     cfg.ResearchOn,
		pins:           cfg.Pins,
		journal:        cfg.Journal,
		doctor:         cfg.Doctor,
		bench:          cfg.Bench,
	}
	s.doctorCache.now = time.Now
	if s.doctor == nil {
		s.doctor = func() DoctorView { return DoctorView{} }
	}

	// Default any unset collector seam to an always-unavailable / typed-Unknown no-op,
	// so a Server constructed without the Plan-03 seams still degrades honestly
	// (panels render "unavailable") instead of nil-panicking in a handler.
	if s.scrapeMetrics == nil {
		s.scrapeMetrics = func() (metrics.PerfSnapshot, bool) { return metrics.PerfSnapshot{}, false }
	}
	if s.scrapeSlots == nil {
		s.scrapeSlots = func() ([]metrics.Slot, bool) { return nil, false }
	}
	if s.memUsed == nil {
		s.memUsed = func() detect.Bytes { return detect.UnknownBytes("memory reader not wired", "") }
	}
	if s.memEnvelope == nil {
		s.memEnvelope = func() detect.Bytes { return detect.UnknownBytes("envelope reader not wired", "") }
	}
	if s.gpuHwmon == nil {
		s.gpuHwmon = func() detect.GPUHwmonReading { return detect.GPUHwmonReading{} }
	}
	if s.gpuBusy == nil {
		s.gpuBusy = func() detect.Int { return detect.UnknownInt("busy% reader not wired", "") }
	}
	if s.listModels == nil {
		s.listModels = func() ([]ModelView, bool) { return []ModelView{}, false }
	}

	// Default the cumulative-usage writer seams to honest no-ops so a Server constructed
	// without the wiring never writes usage.json and never nil-panics in
	// handleMetrics: ReadUsage → empty store (no prior), WriteUsage → silent no-op (never
	// writes), ModelID → "" (Fold keys an empty entry it then discards on no Known
	// counter), CounterSample → typed-Unknown unavailable (no counter folds).
	if s.readUsage == nil {
		s.readUsage = func() usage.Totals { return usage.Totals{} }
	}
	if s.writeUsage == nil {
		s.writeUsage = func(usage.Totals) error { return nil }
	}
	if s.modelID == nil {
		s.modelID = func() string { return "" }
	}
	if s.counterSample == nil {
		s.counterSample = func() (metrics.CounterSample, bool) { return metrics.CounterSample{}, false }
	}

	// Pins/Journal: an always-empty / always-unavailable default so a Server
	// constructed without these seams renders the panels honestly instead of
	// nil-panicking in handlePins/handleJournal.
	if s.pins == nil {
		s.pins = func() PinsView { return PinsView{} }
	}
	if s.bench == nil {
		s.bench = func() BenchView { return BenchView{} }
	}
	if s.journal == nil {
		s.journal = func() JournalView { return JournalView{} }
	}

	// Parse the embedded shell + sub the assets FS once at construction so a parse
	// failure surfaces here (and is panicked, since the embed is compiled-in and
	// cannot legitimately fail) rather than per-request.
	sub, err := Assets()
	if err != nil {
		panic("dashboard: embedded assets unavailable: " + err.Error())
	}
	s.assets = sub
	tmpl, err := template.ParseFS(sub, "dashboard.html")
	if err != nil {
		panic("dashboard: parse embedded shell: " + err.Error())
	}
	s.shell = tmpl

	s.router = s.routes()
	return s, nil
}

// routes builds the READ-ONLY route table on the standard library's mux, which has
// carried method-and-pattern routing since Go 1.22 — enough for all seven routes here.
//
// Only two wrappers survive. requireSameOrigin gates every /api route and nothing
// else: it is the dashboard's browser-facing trust boundary, so it is applied to the
// API mux as a whole rather than per route, and a route added later cannot be added
// outside it. recoverPanic is kept because a panicking handler would otherwise take
// down the long-lived dashboard service.
//
// Real-IP extraction and request-ID correlation are deliberately absent. The bind is
// 127.0.0.1 by construction, so a forwarded-for header carries no information a
// loopback server should trust, and there is no second process to correlate an ID
// with on a single-user local machine.
func (s *Server) routes() http.Handler {
	// The route table lives in api_tasks.go (apiRoutes) and is frozen by
	// testdata/routes.golden; every mutation registered there sits behind
	// requireSameOrigin below (Host allowlist + JSON content-type + same-origin), so a
	// cross-origin POST never reaches a handler (T-05-11), and neither does a GET
	// or POST whose Host was DNS-rebound to this loopback address (GHSA-3r95).
	api := http.NewServeMux()
	for _, rt := range s.apiRoutes() {
		api.HandleFunc(rt.method+" "+rt.pattern, rt.handler)
	}

	root := http.NewServeMux()
	// "/api/" claims the whole API subtree, so an unmatched path under it is answered
	// by the API mux (404/405) rather than falling through to the UI handler.
	root.Handle("/api/", requireSameOrigin(api, s.port))
	// Embedded single-page UI. Mirrors spaHandler: fs.Sub + http.FileServer with a
	// fallback to the html/template shell.
	root.Handle("/", s.staticHandler())

	return recoverPanic(root)
}

// recoverPanic turns a panicking handler into a 500 instead of a dead server. The
// dashboard runs as a long-lived user service, so an unhandled panic in one request
// would otherwise end the process and take the UI down until systemd restarted it.
//
// http.ErrAbortHandler is re-panicked rather than swallowed: it is the sentinel a
// handler raises to abandon a response deliberately, and net/http suppresses its
// own log for it. Treating it as a crash would turn an intentional abort into a
// spurious 500 and a stack trace. This matches what the router's own recoverer did.
func recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			log.Printf("dashboard: panic serving %s %s: %v\n%s", r.Method, r.URL.Path, rec, debug.Stack())
			// If the handler already began writing, the status is long gone and
			// this only appends to the body; the log above is the real record.
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// staticHandler serves the embedded no-build single-page UI. The index "/"
// renders the dashboard.html html/template shell with the config'd ChatPort injected
// into the header chat link (never hard-coded); html/template
// auto-escapes the value. Every other path (dashboard.css, dashboard.js) is served
// verbatim from the embedded assets via http.FileServer (mirroring spaHandler).
func (s *Server) staticHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			s.renderShell(w, r)
			return
		}
		fileServer := http.FileServer(http.FS(s.assets))
		fileServer.ServeHTTP(w, r)
	})
}

// renderShell executes the parsed dashboard.html template with the loopback chat port
// injected. On a (compile-time-impossible) execute error it 500s; the template is
// parsed once at NewServer so a parse failure surfaces at startup, not per-request.
func (s *Server) renderShell(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.shell.Execute(w, shellData{ChatPort: s.chatPort}); err != nil {
		http.Error(w, "dashboard: render error", http.StatusInternalServerError)
	}
}

// shellData is the html/template view model for dashboard.html.
type shellData struct {
	// ChatPort is the Open WebUI host port the header chat link targets,
	// read from config so the link is never a hard-coded 3000.
	ChatPort int
}

// Handler returns the composed handler (for httptest and ListenAndServe).
func (s *Server) Handler() http.Handler { return s.router }

// Addr returns the loopback bind address, built via net.JoinHostPort so it is always
// host:port with an explicit 127.0.0.1 host — never ":8888"/"0.0.0.0" (Pitfall 6 /
// asserted by server_test).
func (s *Server) Addr() string {
	return net.JoinHostPort(s.dashboardAddr, strconv.Itoa(s.port))
}

// ListenAndServe binds the loopback address and serves the dashboard until the
// listener errors. The Addr is loopback-only by construction (Addr()).
//
// The two timeouts bound a client that connects and then stalls. Without a
// ReadHeaderTimeout a peer can hold a connection open indefinitely by dribbling
// request headers, and since Go's default server has no read deadline at all,
// enough such connections exhaust the process (the classic slowloris). Loopback-only
// binding narrows who can do that to a local process, but the dashboard is
// long-lived (a systemd unit), so a stuck local client should not be able to wedge
// it either.
//
// Deliberately NO WriteTimeout: it is an absolute deadline on the whole response,
// and POST /api/models/switch legitimately runs long (it reconciles units and
// restarts the inference service). A WriteTimeout would cut that off mid-swap,
// turning a slow-but-correct switch into a failure.
func (s *Server) ListenAndServe() error {
	return s.Serve(context.Background())
}

// Serve runs the dashboard until the listener errors or ctx is cancelled.
//
// On cancellation it shuts down gracefully: the listener closes, in-flight
// requests are given shutdownGrace to finish, and Serve returns nil rather than
// the http.ErrServerClosed that Shutdown induces (a clean stop is not a failure,
// and the cmd tier maps a non-nil error to a blocked exit).
//
// Honouring the context matters because this process is a systemd unit: systemd
// stops it with SIGTERM, and main cancels this context on that signal. A server
// that ignored the context would sit through the stop until systemd's timeout
// escalated to SIGKILL, turning every `systemctl stop` into a 90-second wait.
func (s *Server) Serve(ctx context.Context) error {
	// The runner outlives the HTTP server by exactly this defer: Close kills a
	// task still in flight, marks its record interrupted, and joins the worker,
	// so the process does not exit with a goroutine still writing to the store.
	if s.tasks != nil {
		defer s.tasks.Close()
	}

	srv := s.httpServer()

	// Listen and wrap synchronously (not inside the goroutine below) so the
	// peer-UID gate (GHSA-6mq8) is in place before the first Accept, and so a
	// bind failure is reported directly rather than only via errCh.
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	guarded := newPeerUIDListener(ln, os.Getuid())

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(guarded) }()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return nil
	}
}

// httpServer builds the configured http.Server. It is separate from ListenAndServe
// so a test can assert the deadlines are actually set without binding a socket.
func (s *Server) httpServer() *http.Server {
	return &http.Server{
		Addr:              s.Addr(),
		Handler:           s.router,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
}
