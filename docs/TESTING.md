# Testing

The `villa` control plane is tested entirely with the Go standard `testing`
package: no third-party test framework, no mocking library, no test runner
beyond `go test`. Nearly every test runs fully offline: there is no live GPU,
podman, systemd, journald, SELinux, or network dependency in the suite.
Host-touching behaviour is reached through injectable dependency seams (fakes), and
hardware/log inputs are frozen as `testdata` fixtures. This keeps the suite
deterministic and CI-safe while still asserting the real orchestration ordering,
the rendered Quadlet bytes, and the iGPU-offload verdicts.

That is host-conditional for a small number of tests:
- `build/sandbox/sandbox_test.go`'s `TestOfficeScripts*` (lines 71, 146, 159) shell
  out to a real `podman run --runtime=krun` when `krun` and the sandbox image are
  present on the host; they are the three slowest tests on the dev host and skip
  (rather than fail) when that prerequisite is absent.
- `cmd/villa/verify_search_test.go:336`'s `TestSearchSSRF` drives
  `websafe.SafeClient` against internal-host URLs, which resolves/dials before the
  connect-time SSRF guard refuses them. That is a real outbound attempt, even
  though no internal address ever connects.

## Test framework and setup

- Framework: Go stdlib `testing` (`go1.26.11`, per `go.mod`). No Jest/Vitest/
  pytest equivalent; assertions are hand-written `t.Errorf` / `t.Fatalf`.
- Helpers: the only external testing import is `github.com/spf13/cobra`,
  used to construct in-memory command objects (`cmd.SetOut`/`cmd.SetErr` into a
  `bytes.Buffer`) so command handlers can be driven and their output captured
  without a real terminal.
- Setup: none beyond a working Go toolchain. There is no global test setup
  file, no fixture database, and no environment configuration step. Run
  `go mod download` once if dependencies are not yet cached, then `go test`.
- Off-hardware by design: the entire suite is pure cores plus frozen
  fixtures, so it passes on a runner with no GPU, podman, or journald. The
  ROCm backend is no exception: its preflight gates, residency
  parser, and swap transaction are all driven by fixtures, never a live gfx1151. The
  on-hardware UAT that exercised a real Strix Halo (Phases 8/9/10) is a separate
  manual step, not part of `go test` (see [On-hardware UAT](#on-hardware-uat)).

## Running tests

The full suite is wired through the `Makefile` and standard `go test`.

Run the entire suite:

```bash
make test
# equivalent to:
go test ./...
```

Run `vet` plus the suite together (the pre-commit gate):

```bash
make check
# equivalent to: go vet ./... && go test ./... && CGO_ENABLED=1 go test -race ./...
```

Run the race detector on its own:

```bash
make test-race
# CGO_ENABLED=1 go test -race ./...
```

This gate is required (CR-01/WR-04). `internal/websafe`
is the project's one intentionally-concurrent pure core (`Loader.Load` fans out
fetch goroutines), so its concurrency invariants MUST be guarded under `-race`, and
the whole tree is run that way so any future concurrent core is covered too. This
is the one target that enables cgo, and only for the TEST binary: `build` and
`build-static` keep `CGO_ENABLED=0`, so the shipped `villa` stays a CGO-free static
binary.

Run the linter:

```bash
make lint
# the version pinned in .golangci-version, fetched via `go run` — nothing
# needs to be on PATH. Configured by .golangci.yml (errcheck, govet,
# ineffassign, staticcheck, unused, gofmt, goimports, misspell, revive).
# Diffs against origin/main; `make LINT_ALL=1 lint` lints the whole tree.
```

Run a single package:

```bash
go test ./internal/orchestrate/...
go test ./cmd/villa/...
```

Run a single test (or a group) by name with `-run` and a regexp:

```bash
go test ./internal/inference/... -run TestRunningServerOffloadVerdict
go test ./internal/modelswap/... -run TestSwapSaveBeforeReconcileAndInferenceOnlyRestart -v
go test ./internal/stackapply/... -run TestTransactRollsBackEveryFailure -v
```

Regenerate the byte-golden fixtures after an intentional change to rendered
output (see [Golden tests](#golden-tests-byte-for-byte-fixtures)):

```bash
go test ./internal/orchestrate/... -update
go test ./cmd/villa/... -update
```

There is no separate `test:unit` / `test:integration` / `test:e2e` split and no
watch-mode target: the suite is a single fast `go test ./...` run.

## Test categories

The suite is organised by the package under test (`<pkg>_test.go` files sit
beside their production code in the same package, so tests can reach unexported
functions). Test files span `cmd/villa` and essentially every package under
`internal/`; `find . -name '*_test.go' -printf '%h\n' | sort -u` is the current
list, and the code map in `CLAUDE.md` says what each package owns.

### Table-driven unit tests

Pure-function logic is covered with table-driven cases and `t.Run` subtests. The
memory-fit math (`internal/recommend`) and the host-readiness gate
(`internal/preflight`) are the clearest examples. Inputs are built from the
typed `detect.Known*` / `detect.Unknown*` constructors so a test can express
"GTT envelope is Unknown but RAM is Known" precisely:

```go
p := detect.HostProfile{
    TotalRAMBytes:       detect.KnownBytes(128<<30, "/proc/meminfo:MemTotal"),
    UsableEnvelopeBytes: detect.UnknownBytes("envelope unreadable", ""),
}
floor, ok := conservativeFloor(p)
```

These tests assert exact numeric outcomes (the ~50%-of-RAM degraded floor, the
headroom fraction, the four fit terms) and invariants such as "a derived floor
must never meet or exceed total RAM."

### Golden tests (byte-for-byte fixtures)

Rendered output whose exact text is a contract (Quadlet unit files and `--json`
payloads) is frozen in `testdata/*.golden` and compared byte-for-byte. A
shared `-update` flag regenerates the fixtures so an intended change is a
reviewable diff.

Each golden directory has its own `-update` flag scoped to its package:

- `internal/orchestrate/testdata/`: the rendered Quadlet units
  (`villa-llama.container.golden`,
  `villa.network.golden`, `villa-models.volume.golden`, the Open WebUI and
  dashboard units). The fixture input is a fixed, deterministic `RenderInput`
  with an absolute host `ModelsDir` (not live `$HOME`) so the golden is stable
  in CI. The container image digest is sourced through the backend
  seam (`inference.ROCmBackendForTest()`), never hand-typed, so the golden
  tracks `Backend.Image()`. `TestRenderContainerGolden` (the rendered `.container`)
  and `TestRenderROCmEnvGroupFrozen` (the ROCm env/`--group-add` block frozen
  byte-for-byte) guard the ROCm render. Refreeze with
  `go test ./internal/orchestrate/... -update`.
- `cmd/villa/testdata/`: command-output goldens
  (`inference-pass.json.golden`, `status.json.golden`, `preflight-pass.golden`,
  `bench.json.golden`, `detect.golden.json`, etc.) that lock the `--json` and
  human-readable command contracts against fixed, non-live `Recommendation` /
  status fixtures. One `update` flag in the `cmd/villa` test package controls
  every command golden; refreeze them all with
  `go test ./cmd/villa/... -update`.

Beyond the byte compare, golden tests also assert specific structural facts
(e.g. the `.container` carries `ContainerName=villa-llama`,
`Network=villa-closed.network`, and an `[Install]` section with
`WantedBy=default.target`).

### Grep-gate seam tests

`internal/inference/seam_test.go` enforces backend-neutrality (Phase-2 success
criterion, INF-03): `TestSeamGrepGate` fails the build if an imperative
backend assumption leaks outside the seam. The seam (the only paths allowed
to hold backend literals) is `internal/inference/` plus
`internal/detect/gpu_amd.go`. The gate walks `internal/` and `cmd/villa`:

- Walk 1 (`internal/`): every non-test `.go` file outside the seam is matched
  against the imperative-leak patterns:
  - `runtime.GOOS` / `GOOS ==` platform branching,
  - container image literals (`kyuz0`, `docker.io/`, the
    ROCm tags `rocm-10.0` / `rocm7-nightlies`, and the sd-server tokens `leejet` /
    `stable-diffusion.cpp`). The `rocm-10.0` alternatives anchor on the
    IMAGE context (`:tag` / `tag@`), so a bare backend NAME as a config value
    (`case "rocm-10.0":`) is deliberately not a hit,
  - container device args (`--device /dev/dri`, `--group-add`,
    `keep-groups`),
  - `podman` process invocations (`exec.Command("podman", …)`),
  - coding-mode and speculation llama-server flags (`seamFlagPattern`): quoted
    literals such as `"--jinja"`, `"--cache-reuse"`, `"--repeat-penalty"` and
    `"--spec-type"`, which belong only to the helpers in
    `internal/inference/llama_server.go`. The anchor on a
    leading double-quote is what lets a doc comment discuss `--cache-reuse` as
    prose without tripping the gate.
- Walk 2 (`cmd/villa`): the OS-orchestration tier legitimately invokes
  podman, so the `podman` pattern is dropped here, but it adds a backend
  marker pattern (`ROCm0`, `HSA_OVERRIDE_GFX_VERSION`, `Memory access fault`)
  alongside the platform/image/device/flag patterns. A single
  `seamFlagPattern` helper feeds both walks, so adding it to one map cannot
  leave the other unguarded. This keeps the cmd-tier
  composers (`cmd/villa/backend.go` and siblings) free of any retyped backend
  literal: they compose the swap cores plus the exported inference
  prove primitives instead.

A second test in the same file, `TestNoRemovedGPURuntimeMarker`, holds ADR-0048's
end state. No unit runs Vulkan, so the test fails when any file under `internal/` or
`cmd/villa` spells `vulkan` or `radv`, in any case. It allows a line that cites
ADR-0048, the embedder's pinned image reference as that exact string, and the files
its two allowlists name by exact path. `TestRemovedRuntimeGateCatchesAPlantedMarker`
proves the gate can fail.

The gate covers imperative leaks only. Phase-1 provenance/remediation strings
that name these tools as findings are data and are not flagged. The gate exists
so a future ROCm/Metal backend (and macOS) can drop in without editing callers.

The same file carries the inverse test, `TestROCmMarkerPresence`. It asserts
the ROCm backend's privilege/residency literals (`ROCm0`,
`HSA_OVERRIDE_GFX_VERSION`, `/dev/kfd`) are still in `backend_rocm.go`,
so a refactor that drops or relocates them also fails CI.

### Grep-gate docs tests

`cmd/villa/docs_gate_test.go` applies the same shape to prose. The tests there
walk every `.md` in the repo and fail the build on a statement the tree has
stopped supporting:

- `TestDocsLinkedPathsExist`: every repo-relative markdown link resolves on
  disk. External URLs and in-page anchors are out of scope (this test does no
  network I/O).
- `TestDocsMakeTargetsExist`: every `` `make <target>` `` the docs tell a
  contributor to run is a target the `Makefile` defines. A `VAR=value` prefix is
  skipped, so `` `make LINT_ALL=1 lint` `` resolves to `lint`.
- `TestDocsNoRetiredClaims`: a line-scoped denylist of claims that were
  true once. Each entry carries the reason it was retired, which is what the
  failure prints. `retiredClaims` in the test is the list; it is deliberately
  not restated here. It was seeded from the claims a full audit of this repo
  found still asserted, one of which had survived in four files long after
  the behaviour it described was deleted.
- `TestDocsGoVersionMatchesGoMod`: a doc line that restates `go.mod`'s `go`
  directive must agree with it. Seeded by a drift: three docs said the
  module declared `go 1.26.2` long after it moved to `1.26.10` for GO-2026-6809.
  The gate is scoped to lines that also mention `go.mod`, so it judges only
  sentences claiming to report the directive, and only the three-component form
  (`Go 1.26+` is a floor, and a floor does not rot when the patch moves). Any
  other Go version in prose, such as the toolchain that fixed a given CVE, is
  out of scope. `TestGoVersionPatternScoping` is the proof the pattern can fail.

Each claim requires several tokens to co-occur on one line and carries an
`unless` list, so a doc can still discuss a retired behaviour historically
(which these docs deliberately do, to stop it being reintroduced) without
tripping the gate.

> When you retire a behaviour, add its claim to `retiredClaims` in the same
> commit that removes it. Otherwise the gate only records what someone already
> had to find by hand.

Read the gate's limits before trusting it. It sees dead references and retired
claims, both decidable from the tree. It cannot see an
enumeration that has gone incomplete, a description that is wrong, or
prose that is stale but self-consistent: a sentence naming a test-function count
that the suite has since grown past does not trip it, and neither does a package
list naming 24 of the packages that exist. (This paragraph used to give two live
numbers as its example, and both had rotted by the next release.) Those still
need someone reading the doc against the code. The defence against that class
is to keep enumerations out of prose, so the docs point
at `ls internal/`, `newRoot`, and `grep -rn "func live" cmd/villa` instead of
restating them.

It needs no CI wiring: it is an ordinary Go test, so `make test`, `make check`,
and CI's existing `go test ./...` step all run it.

### Dependency-seam (fake) tests

Flows that would otherwise touch a live host are tested through an injectable
`Deps` struct whose fields are functions. Each test wires a fake
`install.Deps` / `lifecycleDeps` / `modelswap.Deps` / `listDeps` to stubs and uses
counters and a recorded call order to assert exactly which seams fired:
idempotency, consent, model-pull, config-persist, restart targeting. The install
flow's tests live beside the flow (`internal/install/flow_test.go` and siblings)
and drive `install.Run` directly; `cmd/villa/install_test.go` keeps only the
live-adapter tests (the readiness poll, the proof evaluators, the binary-path
resolver).

Invariants asserted this way:

- Save-before-restart ordering (`internal/modelswap`,
  `TestSwapSaveBeforeReconcileAndInferenceOnlyRestart`): a fitting model swap
  must run `pull → save → write → restart` in that order, and the restart must
  target only the inference service (the network/volume units are left
  untouched). The test records every seam call into a `callOrder` slice and
  asserts `pullIdx < saveIdx < writeIdx < restartIdx`. A no-op swap skips the
  restart entirely (WR-06).
- Capture-before-mutate + verbatim rollback (`internal/stackapply`, the
  swap transaction frame): a swap must run capture, save, apply, restart and
  prove in that order (`TestTransactCutsOverInOrder`), restart only the
  changed services that are running (`TestTransactRestartsOnlyRunningChangedServices`),
  refuse the swap if the snapshot can't
  be captured (`TestTransactCaptureFailureRefuses`), and on any later failure restore
  the prior units and config (`TestTransactRollsBackEveryFailure`). A swap that
  changes no unit is a no-op (`TestTransactNoUnitChangedIsANoOp`). A removed backend
  name is the exception: the frame saves `backend = "rocm"` and runs the proof even
  with no unit changed (`TestTransactAppliesARemovedBackendUnderTheProof`), and a
  failed proof keeps the old name (`TestTransactRemovedBackendRollbackKeepsTheOldName`).
  The resident delta (ADR-0050, `internal/stackapply/transact_resident_test.go`): an
  added slot is started and proven (`TestTransactStartsAndProvesAnAddedSlot`), a
  dropped slot is stopped and its unit removed (`TestTransactStopsADroppedSlotAndRemovesItsUnit`),
  a rollback removes the added unit, restores the dropped one and restarts what ran
  (`TestTransactRollbackUndoesTheResidentDelta`), and a busy dropped slot refuses with
  nothing written (`TestTransactRefusesABusyDroppedSlotWithNothingWritten`). The
  resident verbs' own suite (`cmd/villa/model_resident_test.go`) runs on the real
  `Transact` and the real `stackapply.Apply` over a fake host, and `villa layout
  apply`'s Change is tested against a fake frame in `internal/layout/apply_test.go`,
  down to a failed proof restoring all six fields and every unit byte for byte
  (`TestApplyRollsBackEverySixFieldsAndEveryUnit`).
- Block-before-side-effects (`cmd/villa/lifecycle_test.go`,
  `internal/install/flow_test.go`): when an upstream step fails (e.g. the model
  file cannot be resolved from the catalog), the flow must return the blocked
  outcome having fired zero write/reload/start seams; it must never render a
  container whose `-m` points at a fabricated GGUF (WR-08). Counters assert
  `writeCalls == 0 && reloadCalls == 0 && len(startCalls) == 0`.

These tests also pin the exit-code contract used by the cobra layer
(`internal/preflight` / `cmd/villa/preflight.go`):

| Exit code | Meaning |
|-----------|---------|
| `0` (`exitPass`) | all checks pass |
| `1` (`exitBlocked`) | an un-overridden BLOCK check failed |
| `2` (`exitWarn`) | passed with warnings (or an overridden block) |
| `130` (`exitInterrupted`) | SIGINT/SIGTERM during the run (128+SIGINT) |

`exitInterrupted` applies to every command, preflight included: `main` runs the
command tree under a signal-cancelled context, so a Ctrl-C unwinds through each
command's cleanup instead of
killing the process mid-run. It is deliberately distinct from the verdict codes
above so a scripted caller can tell an interrupt from a BLOCK. See
`cmd/villa/main_test.go`.

### Offload-assertion tests

`internal/inference` carries the proof-of-residency logic: the verdict that the
model loaded onto the iGPU and did not fall back to the CPU unreported.
These tests drive frozen fixtures, not a live server:

- `offload_test.go` runs `scrapeOffloadLog` against captured fixtures with the
  ROCm markers: a ROCm device line, with or without `offloaded N/N` -> PASS;
  a partial offload or `offloaded 0` -> FAIL; a CPU fallback with no ROCm
  device, or an empty/truncated log -> WARN (could not evaluate, never a
  false FAIL). A sysfs-delta variant reads
  `mem_info_gtt_used` fixtures and bands the GTT delta against the model weight
  (`≥ 0.5×weight → PASS`, `< 0.1×weight → FAIL`, in-between -> WARN). It reads
  through the `detect` sysfs seam and never hard-codes `card0`.
- `running_offload_test.go` covers the already-running-server verdict: residency
  proven by the journald `load_tensors: <device> model buffer size = N MiB` line,
  where the device token comes from the backend's markers (`ROCm0` for the ROCm
  backend, `TestRunningServerROCmResidency`), corroborated by a point-in-time GTT floor
  (`TestGTTFloorCorroboration`), with `/props` used only as a config-identity
  drift overlay (`TestRunningServerOffloadPropsDrift`). A ROCm "Memory access
  fault" line forces FAIL (`TestScrapeLoadTensorsResidencyFault`). The v1.1
  code review added regression tests for the device-buffer parse:
  `TestScrapeLoadTensorsResidencyMaxNotLast` (the largest buffer wins even when
  it is not the last line) and `TestScrapeLoadTensorsResidencyEmptyDeviceToken`
  (an empty device token never mis-keys the residency proof). Every signal
  degrades to a typed Unknown -> WARN, never a false PASS.

The ROCm preflight gates are tested in
`internal/preflight/checks_rocm_test.go`: gfx/kernel/firmware/HSA-override/image
checks, each covering its FAIL and pass branches (e.g.
`TestRunROCmFirmware` exercises both a denied firmware version and an unknown one),
plus `TestRunROCmOffHardwareNoFalseFail` proving the gates never over-block when
run off a real gfx1151.

### Honest benchmark tests

`internal/bench` (the `villa bench` core) verifies the
measurement discipline, not a host effect: warmup runs are
discarded from the stats (`TestWarmupDiscarded`), prompt-processing and
token-generation rates are reported separately (`TestSeparatePPTG`), a
non-resident or memory-exhausted run is voided rather than scored
(`TestVoidNonResident`, `TestVoidExhaustionWarn`), and a cancelled context stops
the run promptly (`TestCancelStopsMeasuringPromptly`, `TestCancelStopsWarmupPromptly`).

When speculation is on, `villa bench` also reports draft acceptance (accepted
drafts over drafted tokens) beside pp and tg, median over only the runs that
drafted (`TestAcceptanceStats`). A tg number alone cannot be compared across
prompts, because acceptance moves decode speed between them.
The off path stays byte-identical to the existing `bench.json.golden`/
`bench-compare.json.golden` (`TestBenchOffPathGoldensUnchanged`); a drafted run's
contract is frozen separately in `bench-speculation.json.golden`.

## Writing new tests

- File naming: Go convention: `<file>_test.go` beside the code it tests,
  in the same package (`package orchestrate`, `package inference`, ...) so
  unexported helpers are reachable. Test functions are `func TestXxx(t *testing.T)`.
- Subtests: group related cases with `t.Run(name, func(t *testing.T){…})`;
  the suite uses this for both table cases and named scenarios.
- Fakes over mocks: to exercise a command that touches the host, build the
  package's `*Deps` struct with stub functions rather than mocking; see
  `newFakeInstallDeps`, `newFakeLifecycleDeps`, `newSwapStub`. Record calls in a
  counter or a `callOrder` slice and assert the exact seam interaction.
- Fixtures, not live IO: put captured stderr/sysfs/JSON inputs under the
  package's `testdata/` directory and read them via a `readFixture(t, rel)`
  helper. `testdata/` is ignored by the Go toolchain so fixtures never compile.
- Golden output: if your test asserts rendered text byte-for-byte, follow
  the `-update` discipline: gate the write behind the package's `update` flag
  so `go test ./<pkg>/... -update` refreezes the fixture, and keep the fixture
  input deterministic (fixed paths, seam-sourced digests, no live `$HOME`).
- Mark helpers: call `t.Helper()` at the top of any assertion/fixture helper
  so failures report the caller's line.
- Temp dirs: use `t.TempDir()` for any path a fake needs to write into; it
  is auto-cleaned and unique per test.
- Concurrency: if your code starts a goroutine, its test must pass under
  `make test-race` as well as `make test`. `make check` runs both, so a data race
  fails the pre-commit gate and CI's race step alike.

## Coverage requirements

No coverage threshold is configured in the repository: there is no
`coverprofile` gate in the `Makefile` and no coverage tooling wired into CI. To
inspect coverage locally, run:

```bash
go test ./... -cover
go test ./... -coverprofile=cover.out && go tool cover -html=cover.out
```

The suite is large and grows with every verb, so this doc does not carry a count
that would go stale. To take one:

```bash
find . -name '*_test.go' | wc -l                      # test files
grep -rh '^func Test' --include='*_test.go' . | wc -l # test functions
```

Whatever those print is an observed total, not an enforced threshold.

## On-hardware UAT

The automated suite is entirely off-hardware. Validating that a recommended
config loads and runs on a real AMD Strix Halo (gfx1151), the
ROCm backend and the honest benchmark included, is a separate, manual
UAT step performed against a live host (Phases 8/9/10 ran this on real
gfx1151). It is not invoked by `go test` and is not required for CI: the unit
suite proves the parsing, ordering, rendering, and verdict logic against frozen
fixtures, while the UAT proves the integrated stack comes up healthy on the
detected hardware.

### Tool server: the two-account check

`villa verify tools` shows cross-user isolation only when two users own indexed chats. A
single-operator box has one, so its `scope` leg says the check was not shown, and the
run below is by hand, under the live-stack mutation protocol (back up `config.toml`,
`pin-state.json` and `~/.config/containers/systemd/` first, mutate only through villa's
verbs, restore and diff afterwards):

1. Add a second admin account in Open WebUI. Each account holds one chat with a distinct
   canary string that appears nowhere else.
2. Run `villa recall index --i-understand-shared-recall`, then `villa verify tools`. The
   `scope` leg now queries as both users and must pass without the not-shown note.
3. In each account, in a chat with the recall tool on, ask for the other account's canary.
   Neither the answer nor either tool result may hold it.
4. Remove the second account, its chat and its transcript, run `villa recall index` once
   more, and confirm `villa doctor` is as it was.

## CI integration

`.github/workflows/ci.yml` runs on every push and pull request. It needs no
services, secrets, or GPU (the suite is off-hardware by design), so it runs on a
standard Linux runner. Its gates, in order:

| Step | What it proves |
|------|----------------|
| CGO-free static build (SC#4) | `CGO_ENABLED=0 go build ./...`. The `villa-websafe` unit bind-mounts this binary into a distroless container with no libc, so a dynamically-linked build fails to exec there. |
| vet + test | `go vet ./... && go test ./...`, mirroring the first half of `make check`. |
| race gate (CR-01) | The whole tree under `-race`, mirroring `make test-race`. |
| `go mod verify` | Supply-chain integrity: `go.sum` hashes match the checksum DB. Stronger than registry-existence checking. |
| lint (new issues only) | golangci-lint at the version in `.golangci-version`, run only `if: github.event_name == 'pull_request'`. Keep that restriction: on a push there is no base for `only-new-issues` to diff against, so the action would degrade, without an error, to linting the whole tree. |
| TUI-stack grep | Asserts the guided install stays on the standard library: no `huh`/`bubbletea`/`lipgloss` reappearing in `go.mod`. |

The local gate that mirrors it:

```bash
make check         # vet + test + test-race
make lint          # the new-issues gate
make build-static  # the SC#4 CGO-free build — `make check` does NOT cover it
```

There is no coverage step in CI, matching the absence of a configured threshold.
