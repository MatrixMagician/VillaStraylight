# Threat model

villa runs a local AI stack on one machine for one person. This page states who
villa trusts, what it does not trust, the boundaries between the two, and the
gaps it has accepted. To report a vulnerability, see [SECURITY.md](../SECURITY.md).

Each control names the file or test that holds it. "Measured" means a hardware
run or a network capture showed the behaviour for the versions named, and no
test holds it between runs.

## Trusted parties

The operator is trusted. The operator is the one local user who runs `villa`,
owns `config.toml`, registers each workspace and answers each approval. A process
that runs as the operator's UID is the operator. villa does not defend against
that process, or against root.

The `villa` binary is trusted, with the vetted pins and the manifest verification
key compiled into it. A pin manifest is no more trusted than the binary that
verifies it.

## Untrusted inputs

- Fetched web content. A page that web search loads can carry a prompt
  injection.
- Model output. A tool call a task proposes, a document a task writes and
  the markdown the chat UI renders all come from the model. A clean grounding
  audit means the auditor found none, and the auditor is the same model.
- The contents of a sandbox. The agent runs as root inside the task VM.
  Everything the guest writes is untrusted, symlinks in the workspace included.
- Documents in a workspace. A downloaded PDF or a cloned repository is input
  the operator did not write.
- Pulled images. A pin proves which bytes run. It does not prove the bytes
  are safe.
- A launched coding agent's own network behaviour. Crush, Claude Code and
  Qwen Code run on the host and decide what they contact.
- Other local accounts and web pages in the operator's browser. Both can
  reach a loopback port.

## Boundaries and controls

| Boundary | Control | Decided in | Held by |
|---|---|---|---|
| Listeners bind loopback only (PRIV-01) | The dashboard refuses a non-loopback address. A rendered unit publishes on `127.0.0.1` or publishes no port. `villa status` reports `LoopbackOnly` from the installed units. | No ADR. PRIV-01 is the requirement id. | `TestNewServerRefusesNonLoopback`, `TestRunDashboardRefusesNonLoopbackBind`, `TestEndpointsNeverWidenBind`, `TestRenderedPublishLoopbackOnly`, `TestRenderOpenWebUILoopbackOnly`; `allLoopback` in `internal/status/status.go` |
| Dashboard API callers | A Host allowlist refuses a DNS-rebinding page. A state-changing request needs a JSON content type and a same-origin signal. Each accepted connection is checked against the owning UID through `/proc/net/tcp`, and a peer that cannot be resolved is refused. | No ADR. GHSA-3r95, GHSA-6mq8. | `internal/dashboard/middleware.go`, `internal/dashboard/peercred.go`; `TestSameOriginGuardRejectsSpoofedHost`, `TestSameOriginGuardRejectsCrossOrigin`, `TestPeerUIDListenerAccept` |
| Inference key | llama-server is started with an api key. villa generates the key once and hands it to units in a 0600 `EnvironmentFile=`, never on an `Exec=` line or a podman command line. `/health` and `/v1/models` stay public. One exception is listed under known gaps. | [ADR-0011], [ADR-0014] | `TestWriteInferenceSecretEnvRoundTrip`, `TestInferenceSecretEnvFilePathContract`, `TestContainerArgsSecretEnvFile` |
| Inference client gate | One client owns the unit's address, the key and every route villa calls. A read of `InferenceSecret`, an address accessor or a route literal anywhere else fails the build unless the gate lists the file with a reason. An in-network curl probe receives the key on stdin, not in argv. | [ADR-0014] | `TestInferenceReachedOnlyThroughClient` in `cmd/villa/inference_apikey_gate_test.go` |
| Networks | `villa.network` routes off-box. `villa-closed.network` and `villa-sandbox.network` are `Internal=true`. The eight services with no runtime egress (the seven, and `villa-tools-recall`), `villa-llama` and each resident slot join the closed network and nothing else. `villa-inferproxy` joins the closed and sandbox networks. Open WebUI joins `villa.network` and the closed network. Known gap 4 says what is unproven. | [ADR-0036], [ADR-0043], [ADR-0011] | `TestClosedServicesJoinOnlyTheClosedNetwork`, `TestInferenceUnitsJoinOnlyTheClosedNetwork`, `TestInferproxyBridgesTheClosedAndSandboxNetworks`, `TestInferenceUnitsCarryNoFetchFlag`, `TestRoutedUnitsKeepTheirNetworks`, `TestRenderToolUnitsNetworks`, `TestRenderClosedNetworkGolden` |
| Doctor's `networks` finding | `villa doctor` compares each running container's networks and each network's `Internal` flag with the rendered units. A mismatch is a BLOCK FAIL, and a read that fails is a WARN. It runs on command, not continuously. | [ADR-0036] | `networks` in `internal/doctor/decide.go`; `internal/doctor/networks_test.go` |
| Tool server | Two fixed units serve read-only tools to Open WebUI, one per privilege: `villa-tools-web` (routed) searches the web and `villa-tools-recall` (closed) searches the caller's own transcripts. No unit joins both networks, none publishes a port, and each requires its own bearer, compared in constant time, on every route but `/healthz`. No tool takes a URL, every route is a `GET`, and every returned text is guarded, fenced and flagged. Recall is scoped by `X-Villa-User-Id`, which Open WebUI fills from the session through the connection's header template, to the file ids in a scope file villa writes from `recall-state.json`; a call with no identity is a 403 and a missing scope a 503. The bearers sit in 0600 env files, never a 0644 unit, and the registration is the rendered environment, with no admin-API write. | [ADR-0042] | `TestToolBearerRequiredOnEveryRouteButHealthz`, `TestToolServerServesOnlyGET`, `TestWebSearchTakesNoURL`, `TestWebSearchFetchesThroughTheSSRFGuard`, `TestRecallRefusesWithoutIdentity`, `TestRecallQueryIsScopedToTheCallersFiles`, `TestRecallDropsHitsOutsideTheCallersFiles`, `TestEveryResultIsFencedAndFlagged`, `TestRateCap` in `internal/toolserver/`; `TestToolSecretNeverInAUnit`, `TestToolUnitsPublishNoPort`, `TestToolsOpenWebUIEnvIsValidJSON`, `TestToolRecallConnectionCarriesIdentityHeader`, `TestToolWebConnectionCarriesNoIdentityHeader`, `TestToolServerGateOffRemovesUnits` |
| `villa-inferproxy` | A sandbox reaches inference only through the proxy. The proxy forwards `POST /v1/chat/completions` and `GET /v1/models`, caps the request body, injects the key, and answers every other route with 403. `villa-llama` does not join the sandbox network. | [ADR-0011] | `TestRunInferproxyRefusesDisallowedRoute`, `TestInferproxyCapsRequestBody`, `TestRenderInferproxyJoinsBothNetworks`; doctor `SBX-02` in `TestSandboxNetworkFindingMatrix` |
| `villa-gateway` | Off unless the operator turns it on (`gateway`, written by `villa install --gateway`). The unit publishes one loopback port, `127.0.0.1:8079` by default, and joins the closed network and nothing else. Every request needs the gateway's own bearer (`gateway_secret`), compared in constant time and checked before the route or the body is read. A request without it is a 401. With it a client gets two routes: `POST /v1/chat/completions` for a model in the table rendered from config, and `GET /v1/models`, answered from that table. Any other route is a 403, a body over 4 MiB a 413, and an id the table lacks a 404, never a fallback to another model. The bearer is not the inference key, and the inference key is not accepted as the bearer. It does not open `/slots`, `/props` or `/metrics`, and it is refused on an inference unit's own port. The gateway drops the inbound bearer and injects the inference key on the upstream leg. A 502 names the requested model and not the upstream. The bearer reaches the unit through a 0600 env file, never a 0644 unit. `villa code --model` gives Crush the gateway bearer in a `crush.json` of villa's own that holds no inference key. Residuals are gaps 17 and 18. | [ADR-0049] | `TestGatewayRequiresItsOwnBearer`, `TestGatewayRefusesRoutesOutsideTheAllowlist`, `TestGatewayUnknownModelIs404ListingTheIds`, `TestGatewayCapsRequestBody`, `TestGatewayForwardsByModelWithTheRealKey`, `TestGatewayBadGatewayBodyHidesTheUpstream` in `cmd/villa/gateway_test.go`; `TestGatewayDecideKeepsTheTwoRouteAllowlist`, `TestGatewayDecideRefusesWhatItCannotRoute`; `TestGatewayJoinsOnlyTheClosedNetworkAndPublishesOneLoopbackPort`, `TestGatewayHoldsNoSecretInTheUnit`, `TestWriteGatewayEnvFileToIs0600`; `TestRenderGatewayPointsCrushAtTheGateway`, `TestCodeModelNeverTouchesTheGlobalCrushJSON`. Measured on the dev host on 2026-12-05 ([#526]): the 401, 403, 413 and 404 cases, the gateway bearer refused on ports 8080 and 8081, and the LAN address refusing the connection. |
| Sandbox | One libkrun microVM per task: a read-only root, one workspace mounted read-write, the sandbox network only, no GPU device and no models volume. With an approved skill staged, the task's staged skills directory is one more mount, read-only (see Approved skills). | No ADR. [Workspace-agent spec] §3.4. | `TestRenderSandboxRunArgs`, `TestSandboxRunMountsNoDeviceAndNoModels`; preflight `PRE-09` in `internal/preflight/checks_sandbox.go` |
| Workspace | `villa workspace add` refuses the home directory, a path outside it, villa's config and data roots, a nested workspace, a sensitive directory and a folder that contains the running `villa` binary. | No ADR. [Workspace-agent spec] §3.1. GHSA-3q4q, GHSA-45r5. | `internal/workspace/workspace.go`; `TestRegisterRefusals`, `TestRegisterRefusesSensitiveDirectories`, `TestRegisterRefusesContainingTheRunningExecutable` |
| Approval | A pure Action × Mode table answers each tool call of a task. An unknown action asks. Deletion asks in every mode. The deletion rule is a command pattern, not a proof. | No ADR. [Workspace-agent spec] §3.3. GHSA-fpjc, GHSA-mmp6. | `internal/approval/approval.go`; `TestDecideTable`, `TestDecideUnknownActionAsks`, `TestDecideAutoModeNeverBypassesDeletion`, `TestDeletionAsksInAutoMode`, `TestSessionAllowNeverAutoGrantsADeletion` |
| Approved skills | A task sees a skill only if the operator approved its bytes. Crush's three embedded skills are disabled, and a workspace that holds a project skill directory is refused. `villa skill approve <name>` records a sha256 of the tree under `$XDG_CONFIG_HOME/villa/skills/<name>/` (each file's path, executable bit and bytes) and refuses a symlink or other non-regular file, a missing `SKILL.md`, a name Crush would reject and the three embedded names. At launch villa copies each approved skill beside the task record, hashes the copy and mounts read-only at `/skills` only a copy that matches, so the hash covers the bytes the task can read and a later edit of the source does not reach a running task. A changed skill is left out, named in the task log and a `villa doctor` WARN. A lost or corrupt `skills.json` approves nothing, and a name in it that is not a valid skill name is skipped before it reaches a path. The task record lists what was mounted, with the hash villa read. The observations and the grounding audit read a `/skills` path from the staged copy, never from the workspace. An approved skill does not taint the task. Residuals are in gap 19. | [ADR-0051], [ADR-0040] | `TestHashTreeIsStableAndSensitive`, `TestHashTreeRefusesAnythingButRegularFiles`, `TestCheckRefusesWhatCrushWouldRejectOrHide`, `TestStateRoundTripsAndFailsClosed`, `TestStageCopiesAnApprovedSkillAndHashesTheCopy`, `TestStageSkipsAChangedSkillAndNamesIt`, `TestStageNeverTouchesAnInvalidNameFromTheDocument` in `internal/skill/`; `TestRenderSandboxRunMountsStagedSkillsReadOnly`, `TestApprovedSkillsAreStagedMountedAndRecorded`, `TestAGuestPathIsReadFromTheRootItIsMountedFrom`, `TestChangedSkillIsAWarnNamingItAndTheFix`, `TestWorkspaceHoldingProjectSkillsIsRefusedAtSubmit`, `TestLiveRenderSandboxArgsRefusesAWorkspaceWithProjectSkills`. Measured on the dev host on 2026-12-05 ([#525]): the mount shown read-only by `podman inspect`, a skill followed, and an edited skill absent from the next task. |
| Web guard | `villa-websafe` sanitizes, normalizes, classifies and fences fetched content. Its fetch refuses loopback, private and link-local addresses at connect time and again on each redirect. The guard reduces and flags. It never claims safe: a detection annotates the result, and the content still reaches the model. The tool server runs it on each search snippet and fetched page (sanitize, normalize, classify, fence) and, without the sanitize step, on each recall passage. | [ADR-0002], [ADR-0042] | `TestGuardSeamOrder`, `TestClassifyFlagNotBlock`, `TestSSRFRejectSet`, `TestRedirectRevalidation`, `TestNoInjectionSafeCopy` in `internal/websafe/` |
| Research task | `villa research` runs in the dashboard's runner on the host with no sandbox, no file tool and no shell, so an injection in a page has nothing to act on except the report text. Web calls go through the in-network helper curl with the question, URLs and loader bearer on stdin, never argv. Page text reaches the model only inside the websafe fence, in user-role messages labelled by number; a page that is not exactly a fence is dropped, and the model is shown no URL, title or snippet. The task is tainted before the first fetch. The budget is fixed and capped (4 rounds, 30 minutes soft). The report is plain text, flagged and defanged, with villa's source list behind a per-report token. It cannot write a file, run a command or reach a workspace. Residuals are gaps 15 and 16. | [ADR-0045], [ADR-0040] | `TestRunFencedTextReachesTheModelOnlyAsUserData`, `TestRunDropsAPageThatIsNotOurFence`, `TestSearchSendsTheQueryOnStdinNotArgv`, `TestRunSetsTheTaintOnceBeforeTheFirstFetch`, `TestInspectFlagsEveryActiveShape`, `TestDefangBreaksEverythingTheDetectorFlags`, `TestRenderIsPlainTextWithAnUnforgeableList`, `TestBudgetResolve` |
| Pins and the pin manifest | An image pin is a digest and a release-asset pin is a checksum. `pins.Table()` is the allowlist. A pin manifest is ed25519-signed and may change values only. villa refuses a bad signature, an unknown component, a redirected registry and a serial below the floor, and treats an expired manifest as absent. The signing key is kept offline. | No ADR. [Update spec] §4, [RELEASING.md]. | `TestEveryDigestPinnedImageInTheTreeIsInTheTable`, `TestLookupIsTheAllowlist`, `internal/manifestverify/verify_test.go`. The offline key is a procedure in [RELEASING.md]; no enforcing test found. |
| Launched-agent environment | `villa code` appends a fixed set of telemetry and update switches for each agent. The environment is the control, because a project settings file can loosen a settings-only opt-out. The tests hold the variables. What an agent then sends is measured, by one network capture per vetted version. A different installed version is a WARN and the agent still launches. | [ADR-0039] | `lockdownEnv`, `claudeEnv` and `qwenEnv` in `internal/agent/`; `TestCodeLockdownEnv`, `TestRunClaudeReadyToLaunch`, `TestRunQwenReadyToLaunch`, `TestUnvettedVersionWarnsAndStillLaunches`; captures in `docs/prototype/qwen-code/RESULTS.md` |
| Seam grep gate | Image literals, device-access flags and backend markers stay in `internal/inference`, `internal/detect/gpu_amd.go` and the `internal/orchestrate` files the gate allowlists. The pin test above scans that file list. | No ADR decides it. | `TestSeamGrepGate` in `internal/inference/seam_test.go` |

Open WebUI, SearXNG, `villa-websafe` and `villa-tools-web` stay on the routed
network because they fetch. `villa verify search` (`cmd/villa/verify_search.go`) is the on-command
proof that bounds their outbound. It is a measurement, not a standing control.
`villa verify tools` (`cmd/villa/verify_tools.go`) is the same kind of proof for the tool
server: its contract, its refusals, the placement of each unit on its one network with a
positive-controlled probe that the recall unit has no route off-box, and one real call.

## Known gaps and accepted residuals

1. Crush checks for a release at every start ([#389]). The pinned Crush
   contacts `api.github.com` on each launch, and v0.101.0 still has no switch for it.
   The request carries the client IP and the Crush version. That is inferred
   from the binary's symbol and the traffic shape, because the leg is TLS and
   was not decoded. The opt-in `villa code --offline` points the proxy variables
   at a closed port and exempts only the model server (`internal/agent/offline.go`,
   `TestOfflineContractEveryAgent`). Measured on 2026-11-14 with the pinned
   Crush: the release check was sent to the proxy and the model turn completed.
   That is a routing check for Crush, not a packet capture of all three agents,
   which [#389] still tracks. The default launch is unchanged.
2. A host-launched agent has a route off-box ([ADR-0054], [#377]). Crush,
   Claude Code and Qwen Code run on the host with the operator's network. The
   launch environment and the capture are evidence for the captured version only.
   An agent's own web tools are outbound by design. villa disables Crush's in
   `crush.json` (`TestRenderRestrictiveTools`) and not the other two agents'.
   A launch with no route was compared and not built. The control is the launch
   environment plus a fresh capture on every pinned-version bump. An agent
   version that ignores an opt-out is caught only at the next capture, and an
   agent started outside `villa code` gets no launch environment.
3. ROCm units run with `seccomp=unconfined` ([#343]). ROCm is the only
   inference backend (ADR-0048) and its flag is in
   `internal/inference/backend_rocm.go`. Nobody has measured whether it can go
   for the chat model. `villa-image` moved to ROCm
   10.0 (#474) without it: on the dev host on 2026-11-28, sd-server on the
   villa-built image placed every param on ROCm0 and rendered under podman's
   default seccomp profile with `/dev/kfd` and `/dev/dri` alone, so the unit
   renders the device pair and nothing else (`ImageGPUAccess`), as does
   `villa-stt` (`STTGPUAccess`, #475). The former Vulkan chat unit did not carry
   it either: measured on the dev host on 2026-11-14, it served the live model
   with its projector and n-gram speculation without the flag.
4. The inference port is published on loopback ([ADR-0043]). `villa-llama` and
   each resident slot join `villa-closed.network` only, and `villa-inferproxy` joins
   it and the sandbox network, so none has a route off-box
   (`TestInferenceUnitsJoinOnlyTheClosedNetwork`; proven on the live stack on
   2026-11-14, [#364]). The residual is the publish: `127.0.0.1:8080` is
   reachable by any local process, and the inference key is the control there. The
   publish working from an internal-only network is measured on podman 5.8.7 and
   6.1.3, not guaranteed for every rootless network backend.
5. Markdown-image exfiltration is not closed ([ADR-0002]). The model can emit
   a markdown image whose URL carries data, and the operator's browser fetches
   it, outside every container. `TestMarkdownImageResidualDocumented` keeps the
   note in `internal/websafe/doc.go`. [#360] leaves it out of scope, and no issue
   tracks closing it. With the tool server on, the recall tool gives an injected
   model a new way to read private text before it writes the image.
6. Deletion approval is a pattern, not a proof ([Workspace-agent spec] §3.3,
   §12). The rule matches `rm`, `rmdir`, `unlink`, `shred`, `trash`, `git clean`
   and `find -delete`. Under `--auto` a write is allowed and so is
   `python3 script.py` on a workspace path (`TestDecideExecuteAutoAllowlist`),
   so a script the task wrote can delete or overwrite files in the workspace
   without asking. The workspace bounds what it reaches.
7. A workspace file can carry a prompt injection ([#404]). A task reads
   workspace files, and the approval answer does not change after it has read
   one. The per-source taint decided on 2026-11-14 ([ADR-0040]) covers web
   content only, and files do not taint. The mechanism exists: a tainted task
   asks for every write and execute, under `--auto` too
   (`TestTaintedWriteAndExecuteAsk`, `TestTaintMovesAutoWritesToAsk`). The first
   source is `villa research` ([#408], built, [ADR-0045]): the research runner
   taints the task before its first fetch (`TestRunSetsTheTaintOnceBeforeTheFirstFetch`,
   `TestResearchTaintLandsBeforeAPageReachesTheModel`). A research task has no
   write or execute action, so the taint gates nothing in it. It is on the record for
   anything that later takes the report as input. The taint is a pattern, not a
   proof, the way the deletion rule is. The sandbox bounds the damage to one
   workspace.
8. Root inside the task VM ([Workspace-agent spec] §3.4, §12). krun ignores
   `--user`, so the guest runs as uid 0. The VM is the boundary.
9. A resident set puts the inference key in a unit file ([ADR-0011]). With
   resident models, the Open WebUI unit carries the key in an `Environment=`
   line (`OPENAI_API_KEYS`, `internal/orchestrate/openwebui.go`), and unit files
   are written at 0644 (`unitFileMode`, `internal/orchestrate/reconcile.go`).
10. A tool call has no approval ([ADR-0042]). Villa cannot make Open WebUI ask
    before a call. A prompt-injected model can call either tool as often as the caps
    allow: four at once, a burst of thirty, then one every two seconds. The pinned
    Open WebUI has a per-call approval mode that a user chooses in a chat, and villa
    does not render or force it.
11. A web search query leaves the box, and the model writes it ([ADR-0042]).
    SearXNG sends the query to the engines in `searxngEngines`. An injected model can
    put up to 512 runes of chat or recall text into each one, and nothing flags it.
    It reaches the search engines, not a host the attacker picks.
12. Web and recall tools can be on in the same chat ([ADR-0042]). Villa cannot
    stop it, and the pairing already exists without the tool server: the recall
    collection is attached to the served model, and native web search can be on in
    the same chat.
13. The recall unit can read every vector in Qdrant ([ADR-0042]). Qdrant has no
    API key, so the per-user scope is the unit's code, and every closed-network peer
    already has the same reach. The identity header and Qdrant's layout are Open
    WebUI's, read at the pinned image and not observed on a running container, so a
    pin bump can change either. `villa update chat` does not prove the tool server.
    Each failure constructed is closed: a 403, an empty result or a 502.
14. Native recall stays shared ([ADR-0042]). On a box with two users that
    acknowledged shared recall, the tool is per user and the attached collection is
    not. The tool is narrower than the path it sits beside and does not narrow it.
15. A research report is model output over untrusted input ([#408],
    [ADR-0045]). `villa research` reads pages the operator did not choose and a
    model writes the report from them. villa flags and defangs what it can see
    in the body (a URL, `www.` address, `//host`, tag, link, image or definition,
    after NFKC normalisation) and writes it as plain text, with its own source
    list behind a per-report token the body cannot contain. It does not, and
    does not claim to, make the report true or safe. Prose can still mislead in
    the direction a page pushed it, a model can write a persuasive false claim
    under a valid `[n]` marker, and a viewer that linkifies plain text can still
    link a retyped address. The grounding audit checks claims against the
    fetched text with the same blind spot as every audit here: the auditor is
    the model that wrote the report. A Markdown sanitiser was tried first and
    rejected after review found three bypasses; the reasoning is in the ADR.
16. A research task's queries leave the machine ([ADR-0045]). Its queries go
    through SearXNG to the engines in the rendered `settings.yml`, exactly as
    chat web search's do, up to three queries a round and four rounds. The
    model also writes the follow-up queries from page text, so a page can
    steer what is searched; nothing but the question and public pages is
    available to put in one.
17. The gateway port is published on loopback ([ADR-0049]). With the gateway
    on, `127.0.0.1:8079` is reachable by any local process and by a page in the
    operator's browser, as port 8080 is in gap 4. The bearer is the control
    there. Without it a caller gets the 401 and nothing else: measured on the
    dev host on 2026-12-05 for no bearer, a wrong one, the inference key, a
    lower-case scheme and a key with no scheme ([#526]). The handler sets no
    CORS header; that is read from `cmd/villa/gateway.go`, and no test holds it.
    A holder of the bearer can run chat completions on every configured model
    and list their ids. The gateway has one bearer for every client and no rate
    limit, so a holder can keep the GPU busy, and villa cannot tell one client
    from another. The bearer sits in `config.toml`, in `gateway/gateway.env` and,
    after `villa code --model`, in `crush-gateway/crush.json`, each written at
    0600, and wherever the operator pastes it for an editor or a script. The
    gateway process also holds the inference key, for the upstream leg, on the
    closed network only. `villa install --gateway` itself was not run on
    hardware: the gate was set by hand and applied with `villa up`.
18. Turning the gateway off leaves its bearer on disk ([ADR-0049]). With
    `gateway = false`, `villa up` removes the unit and the port closes
    (measured, [#526]). `gateway/gateway.env` stays, with the bearer in it, and
    `gateway_secret` stays in `config.toml` until the next save. Nothing listens
    while the gate is off. Read from the code, not run: a gate turned back on
    while `gateway_secret` is still in `config.toml` serves with the same
    bearer.
19. An approved skill is trusted on its bytes, and it is not the only skill
    text a model can find ([ADR-0051]). An approval records a hash, not a
    review, and an approved skill does not taint the task. A skill approved
    unread can therefore steer `--auto` writes inside the workspace, bounded by
    the sandbox and the workspace as in gaps 6 and 7. Its name and description
    are in the system prompt of every task, and reading it never reaches the
    approval table: Crush asks for no permission to read a skills path (read
    from its source at the pinned tag, and no task in the run asked). A path
    under `/skills` is outside the workspace, so the auto-mode allowlist does
    not cover a script run from there (read from `internal/approval/approval.go`;
    no test names `/skills`). Measured on the
    dev host on 2026-12-05 ([#525]): the mount does not make the model read it.
    With a file at `skills/<name>/SKILL.md` in the workspace and an instruction
    that named the skill and gave no path, the model read the workspace file,
    and the document did not carry the approved skill's marker. With an
    instruction that did not name the skill, the model did not read it at all.
    The check that a hand-edited name in `skills.json` is skipped ran against a
    copy of the config and data roots, not the live ones.

[ADR-0002]: adr/0002-the-web-guard-flags-injection-it-never-blocks.md
[ADR-0011]: adr/0011-the-sandbox-reaches-inference-through-a-v1-proxy.md
[ADR-0014]: adr/0014-one-authenticated-inference-client.md
[ADR-0036]: adr/0036-services-with-no-runtime-egress-join-a-closed-network.md
[ADR-0039]: adr/0039-a-launched-coding-agent-runs-with-its-telemetry-off-and-a-capture-to-show-it.md
[ADR-0040]: adr/0040-web-content-in-a-task-taints-it-per-source.md
[ADR-0042]: adr/0042-the-tool-server-is-two-fixed-units-one-per-privilege.md
[ADR-0043]: adr/0043-inference-joins-the-closed-network.md
[ADR-0045]: adr/0045-research-is-a-host-side-task-that-reads-the-web-through-websafe.md
[ADR-0049]: adr/0049-one-gateway-unit-routes-v1-by-model.md
[ADR-0051]: adr/0051-a-task-mounts-only-the-skills-the-operator-approved-by-hash.md
[ADR-0054]: adr/0054-a-launched-coding-agent-keeps-its-route-off-box.md
[Workspace-agent spec]: spec/v1.11-workspace-agent.md
[Update spec]: spec/v1.8-villa-update.md
[RELEASING.md]: RELEASING.md
[#343]: https://github.com/MatrixMagician/VillaStraylight/issues/343
[#349]: https://github.com/MatrixMagician/VillaStraylight/issues/349
[#360]: https://github.com/MatrixMagician/VillaStraylight/issues/360
[#364]: https://github.com/MatrixMagician/VillaStraylight/issues/364
[#377]: https://github.com/MatrixMagician/VillaStraylight/issues/377
[#389]: https://github.com/MatrixMagician/VillaStraylight/issues/389
[#404]: https://github.com/MatrixMagician/VillaStraylight/issues/404
[#408]: https://github.com/MatrixMagician/VillaStraylight/issues/408
[#525]: https://github.com/MatrixMagician/VillaStraylight/pull/525
[#526]: https://github.com/MatrixMagician/VillaStraylight/pull/526
