---
status: accepted
---

# One gateway unit routes /v1 by model

The resident set holds several models loaded at once, each in its own slot on its
own loopback port. `allocResidentPort` hands out ports from 8081 upward
(`cmd/villa/model_resident.go:48`, `:765`). Open WebUI sees every slot, because its
unit lists one base URL per endpoint (`internal/orchestrate/openwebui.go:214-223`).
No other client does. `villa code` renders one fixed base URL,
`http://127.0.0.1:8080/v1` (`internal/agent/render.go:35`), and an editor or a script
must be pointed at one port, which means one model. `villa-inferproxy` forwards its
two routes to `villa-llama` only (`cmd/villa/inferproxy.go:217`).

Issue #462 asks for one loopback `/v1` endpoint that routes by the request's `model`
field to the primary and every resident slot, with the routing table rendered from
config and the real key injected on the upstream leg.

Four facts in the tree shape the design.

- **No request has ever been routed by model id.** Every unit is rendered with `-m`
  and no served-name flag (`internal/inference/backend_rocm.go:115-122`), and
  `servedModelID` relies on llama-server ignoring the request's `model`
  (`internal/agent/render.go:193-206`). The ids a router matches must come from
  config, never from an upstream's own `/v1/models`.
- **The primary serves the served model, not always `cfg.Model`.** In swap-residency
  coding mode `villa-llama` serves the coder model (CONTEXT.md, Served model).
- **The proxy's inbound leg has no credential by design.** ADR-0011 trusts the
  sandbox network's topology, because nothing but a task VM can dial it. A
  host-published port has no such topology. Any local process and any browser tab can
  dial `127.0.0.1`, which is the surface GHSA-qxg9 closed.
- **A relay is outside the inference client.** ADR-0014 allows `villa-inferproxy`'s
  forward leg as a named exception because it relays requests and does not originate
  them (`cmd/villa/inference_apikey_gate_test.go:79`). Any gateway needs the same kind
  of entry, with its reason.

## Options

### A. Extend `villa-inferproxy`

Give the existing proxy a routing table and a second, host-published listener.

- It reuses the forwarding code (`buildInferproxyHandler`,
  `cmd/villa/inferproxy.go:167`), the unit, the pin and the ADR-0014 gate entry. No
  new unit joins the subsystem unit registry.
- The proxy renders only when `subsystem.SandboxOn` (`internal/orchestrate/render.go:367`)
  and belongs to the `Sandbox` subsystem (`internal/subsystem/units.go:65`). A host
  gateway is wanted with the workspace agent off, so the unit would answer two gates
  and move with two subsystems.
- One process would hold two trust zones. The sandbox listener takes no credential and
  the host listener must take one. A mistake in which listener is published reopens
  GHSA-qxg9, and the mistake would sit in the process that is a task's only boundary
  to a privileged unit.
- A resident add or remove changes the table, so the resident verbs would restart the
  proxy, as they restart Open WebUI when its unit changes
  (`cmd/villa/model_resident.go:578`). A running task loses its inference stream
  because the operator changed an unrelated slot.

### B. A new `villa-gateway` unit

A second unit in the same shape: the distroless image with the `villa` binary
bind-mounted, running a hidden `gateway-serve` subcommand.

- One trust zone. Every request needs the bearer, and `villa-inferproxy` does not
  change by a byte, so its golden file and the sandbox boundary stay as ADR-0011 and
  ADR-0043 left them.
- It joins `villa-closed` only and publishes one loopback port. ADR-0036 and ADR-0043
  measured that a loopback publish works from an internal-only network, on podman
  5.8.7 and 6.1.3.
- It has its own gate, so it renders with or without the workspace agent.
- It costs one more unit: a template, a golden file, a registry row, a status row and
  a second ADR-0014 gate entry. The two handlers share one route decision, so the
  forwarding code is not copied.

### C. A `/v1` route on the dashboard service

`villa-dashboard.service` is a host process on `127.0.0.1:8888`. It would relay to
each unit's loopback port.

- No new unit and no container. The table would be read from config on each request.
- The issue's acceptance asks for a golden-frozen rendered unit in the registry. This
  option has none.
- The dashboard guards `/api/` with `requireSameOrigin`
  (`internal/dashboard/server.go`) and has no bearer. A `/v1` route needs a second
  auth model on the control plane's port, and an editor would hold a credential for
  the port that also carries the swap and task routes.
- The runner lives in the dashboard service. Long inference streams would share a
  process with task running, and every dashboard restart (`make dev-deploy`, an
  update) would cut them.

## Decision

Option B, with these terms.

- **`villa-gateway` renders under its own gate.** A new `gateway` config flag, written
  by `villa install --gateway` and read only through `subsystem.GatewayOn`. A host
  port is something the operator turns on, as with every other optional unit. The
  unit joins `villa-closed.network` and nothing else, and joins the subsystem unit
  registry under a new `Gateway` kind.
- **The routing table is rendered into the unit.** One row per model: the served
  model to `villa-llama`, and each `cfg.Resident` entry to its
  `orchestrate.ResidentUnitName`. The rows render as fixed `Exec=` tokens, the way
  `buildInferproxyExec` renders its flags (`internal/orchestrate/inferproxy.go:73`).
  The render refuses an id with a character outside `[A-Za-z0-9._-]`. A resident add
  or remove changes the unit text, and the resident verbs restart the gateway when it
  does, as they restart Open WebUI (`cmd/villa/model_resident.go:578`).
- **The route key is the catalog id, in two spellings.** Crush sends the `villa-`
  prefixed id, which exists so the id cannot collide with a Catwalk built-in
  (`internal/agent/render.go:45-47`). The table carries each id bare and prefixed.
  Nothing is stripped at request time.
- **Two routes, as today.** `POST /v1/chat/completions` and `GET /v1/models`, decided
  by one pure function beside `inference.ProxyAllowed`
  (`internal/inference/proxy.go:16`). The gateway answers `GET /v1/models` from the
  table and makes no upstream call. An id the table does not hold, or a request with
  no `model`, is a 404 whose body lists the ids. There is no fallback to the primary.
  The body cap stays 4 MiB (`cmd/villa/inferproxy.go:40`).
- **A bearer on every request, separate from the inference key.** A new
  `gateway_secret`, generated and stored as `tool_web_secret` is
  (`internal/config/villaconfig.go:361`) and delivered through its own 0600
  environment file. The gateway refuses a request without it and injects the real
  `LLAMA_API_KEY` upstream. The inference key opens `/slots`, `/props` and `/metrics`
  on every unit's published port. A client that villa did not launch should hold a
  key that opens two routes.
- **The host port is `gateway_port`, default 8079.** It sits below `residentPortBase`,
  so the slot allocator cannot reach it. `allocResidentPort` and
  `validateResidentPorts` (`internal/orchestrate/resident.go:156`) treat a hand-edited
  value as taken.
- **A task in the sandbox stays on the primary.** `villa-inferproxy` keeps its one
  upstream. Each resident slot is another unit with `seccomp=unconfined` and
  `/dev/kfd` (`internal/inference/backend_rocm.go:98-108`), and ADR-0011 exists to
  keep a task away from those. A task's render names one model for both roles
  (`internal/agent/render.go:392-395`), and nothing in #462 asks for more.
- **`villa code --model <id>` renders the gateway as its provider.** Without the flag
  `villa code` keeps the direct loopback URL and the inference key, so no existing
  `crush.json` drifts.
- **Open WebUI keeps its endpoint list.** Moving it behind the gateway would remove
  ADR-0011's accepted residual, the literal `OPENAI_API_KEYS` line. That is a separate
  change with its own proof.

## Consequences

- One more long-lived unit and one more secret. `gateway_secret` needs the same
  handling as the tool-server bearers, and `villa code --model` adds a second
  villa-owned value to the `crush.json` heal (ADR-0019). An operator-edited
  `crush.json` is reported as drift and never written over, so the implementation
  issue must say how `--model` behaves on one.
- The gateway restarts when the resident set changes, and a model swap that changes
  the served model changes its table too. A stream through it is cut at that moment.
  The busy guard (#461) reads `/slots` on inference units and does not see the
  gateway.
- A request to a stopped slot is a 502 from the gateway, not a 404. The table says
  what is configured, not what is running.
- Doctor's `networks` finding covers the new unit with no code change, because it
  reads the rendered units (ADR-0036).
- The published loopback port is reachable by any local process. The bearer is the
  control, as the inference key is on port 8080 (ADR-0043, residuals).
- CONTEXT.md gains the term "gateway".

## Acceptance plan

Test-first, each test red before its code.

1. A table test over the route decision: a known id returns its upstream, both
   spellings match, an unknown id and an empty `model` return the 404 with the ids.
2. A handler test with a fake upstream: the forwarded request carries the injected
   key and not the inbound bearer, a missing or wrong bearer is a 401, a route outside
   the allowlist is a 403, and a body over the cap is a 413.
3. A render test: the unit is golden-frozen with one resident slot and with none, it
   joins only `villa-closed.network`, and `TestSubsystemUnitsMatchTheRenderedUnits`
   passes with the new registry row. The `villa-inferproxy` golden does not change.
4. A port test: a resident slot is never allocated `gateway_port`, and a config that
   gives a slot that port is refused at render.
5. `TestInferenceReachedOnlyThroughClient` passes with one new entry and its reason.
6. On hardware, with one resident model added: one completion against each id through
   the gateway, an unknown id answered with the 404, and `villa doctor` green. The run
   is recorded in the pull request.

## Questions settled

**The gateway's bearer.** The proposal asked whether the gateway takes its own bearer
or the inference key. The operator answered on 2026-12-05.

- Its own bearer, `gateway_secret` (chosen). It costs a new secret, a new 0600
  environment file and a second healed value in `crush.json`. A gateway client then
  holds a key that opens the gateway's two routes and nothing else.
- The inference key. It needs no new secret, no new environment file and no second
  healed value in `crush.json`. Rejected: it gives every gateway client the full
  surface of every inference unit on loopback, `/slots`, `/props` and `/metrics`
  included.

Accepted on 2026-12-05 by operator approval.

## Implementation notes

Recorded on 2026-12-05, after #526 built this ADR for v1.24. The decision stands. These
are the places the build departs from the text above or goes beyond it.

- **`villa code --model` renders a file of its own.** The text says `--model` adds a
  second villa-owned value to the `crush.json` heal. The build renders
  `~/.config/villa/crush-gateway/crush.json` and launches Crush with
  `CRUSH_GLOBAL_CONFIG` naming that directory. It never reads or writes the operator's
  `~/.config/crush/crush.json`, so that file's heal gained no second value. Reason: an
  operator-edited `crush.json` is drift villa reports and never writes over, and a
  separate file removes the case the Consequences asked the implementation to settle.
  The gateway file follows ADR-0019 with a wider villa-owned set: the bearer, the URL,
  the model list, the selection and `request_timeout` are healed after a `.bak`
  (`agent.VillaOwnedGatewayDrift`), and any other edit is drift.
- **`--model` refuses a model served below 32768 tokens** (`agent.CtxFloor`), before
  launch, and it refuses `--agent claude` and `--agent qwen`. Reason: the rendered file
  tells Crush the model has that window. On hardware Crush's first request was 18,408
  tokens against a slot served at ctx 8192, and the slot answered 400.
- **No verb restarts the gateway.** The text says the resident verbs restart it. ADR-0050
  moved those verbs onto the swap transaction, whose restart of every changed running
  unit covers the gateway for a resident add or rm, a `layout apply` and a model swap.
  A stopped gateway stays stopped.
- **The port refusal sits in the gateway's own render.** The text names
  `validateResidentPorts`. The build leaves that function alone: `gatewayPublish`
  (`internal/orchestrate/gateway.go`) refuses a `gateway_port` equal to the primary's
  port or a slot's, the resident allocator skips the port while the gate is on, and the
  config load refuses a value that is not a port.
- **Liveness is the gateway's 401.** The gateway has no health route, which keeps its
  surface at two routes. The status row and the install wait read the 401 it gives an
  unauthenticated request as up, and doctor's health finding says that in words.
- **The 502 body names the requested model only.** The first build returned the
  transport error, which gave the upstream's DNS name and the resolver address to any
  holder of the bearer. That error now goes to the unit's stderr.
- **`status --json` went from schema 15 to 16.** It gained the `villa-gateway.service`
  row, and `host_port` on each `ports[]` entry, because the loopback list printed the
  gateway's container port (8094) where an operator connects to 8079.
- **Left as built:** with the gate turned off, `gateway/gateway.env` stays on disk with
  the bearer, and `gateway_secret` stays in `config.toml` until the next save.
- **Not run on hardware:** `villa install --gateway` itself (the verifier set
  `gateway = true` and ran `villa up`), an interactive `villa code --model` session
  (the render and a `crush run` against the rendered file were run), and the reworded
  heal warning. The step 6 run is in #526.
