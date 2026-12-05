---
status: accepted
---

# A layout is a named snapshot of the model fields, applied in one swap transaction

Which models are loaded is spread over six fields of `config.toml`: `model`, `quant`,
`ctx`, `speculation`, `vision` and `resident`
(`internal/config/villaconfig.go:127-131`, `:279-298`). Each has its own verb:
`model swap`, `speculation set`, `model resident add` and `model resident rm`. Moving
between two arrangements takes several commands, each one restarts and proves on its
own, and the states in between may not fit the memory envelope.

Issue #463 asks for a saved, named arrangement that is applied in one command, fits
as a whole or is refused, and rolls back as a whole. The issue calls it a "named
stack". This ADR calls it a **layout**, for the reason given under Naming.

Five facts in the tree shape the design.

- **The swap transaction never starts a unit.** `stackapply.Transact` restarts each
  changed unit that is running, plus the proven service
  (`internal/stackapply/transact.go:208-213`). A resident slot the target adds has
  never run, so the frame would leave it stopped.
- **A stack apply never removes a resident slot.** A slot is outside the subsystem
  unit registry, so it is never an orphaned unit (ADR-0035). `model resident rm`
  stops and removes the unit itself (`cmd/villa/model_resident.go:530-542`).
- **A rollback removes nothing.** `stackapply.Restore` writes captured bytes back
  (`internal/stackapply/stackapply.go:257-270`). The unit file of a slot the target
  added would stay on disk after a rollback.
- **No resident slot is ever proven.** The frame proves `TxDeps.Service`, which is
  `villa-llama` (`internal/stackapply/transact.go:186`, `cmd/villa/backend.go:77-78`).
  `model resident add` starts the unit and prints its port
  (`cmd/villa/model_resident.go:567-573`, `:407-409`).
- **Two fit calculations exist and they disagree.** A resident add sizes the primary
  and every slot together through `residentset.Admit`
  (`cmd/villa/model_resident.go:330-334`, `:696-711`). A model swap sizes its target
  through `swapFit` against `recommend.ReservationsFor(cfg)`
  (`cmd/villa/model.go:381-395`), and that list has no row for the resident set
  (`internal/recommend/recommend.go:345-373`). Read from the code, not run: a swap to
  a larger primary does not count the loaded slots.

## Options

The issue's second question is the storage shape.

### A. A whole-field snapshot of a fixed set of fields

The document holds the complete value of each field a layout owns. Apply writes
exactly those fields and leaves every other field of `config.toml` alone.

- "Does this layout match the live config" is an equality test, so `ls` can mark it.
- Save then apply writes the values already there, and the frame reports a `NoOp`.
- An unset field is recorded as unset, so applying a layout saved without speculation
  turns speculation off.
- The set of fields is closed. A layout cannot carry a port, a secret or a subsystem
  gate.

### B. A config fragment merged over `config.toml`

The document holds any subset of fields. Apply overrides the fields present and
leaves the absent ones.

- It allows a layout that pins only the resident set.
- The config's optional fields are `omitempty`, so an absent key cannot say "unset".
  A fragment cannot turn speculation off unless it spells `off`.
- A merge needs a rule for `[[resident]]`: replace the list, or join it by model id.
  Either rule surprises someone.
- "Matches the live config" has no single meaning when two fragments name different
  fields.
- It still needs the closed set of option A, or a fragment could carry
  `inference_secret` or `dashboard_port`.

### C. A copy of the whole `config.toml`

- No field list to maintain.
- The copy carries `inference_secret`, the tool-server bearers and the workspace
  grants. Applying an old layout would revoke a workspace registered since the save
  and restore a secret that has since been regenerated.
- It makes a layout a second backup, and `villa backup` already owns that (ADR-0020).

## Decision

Option A, with these terms.

- **A layout owns six fields.** `model`, `quant`, `ctx`, `speculation`, `vision` and
  the whole `resident` list, each entry with its model, quant, ctx and port. Ports are
  recorded because they are explicit in config for a reason: a derived port renumbers
  later slots (`internal/config/villaconfig.go:379-383`).
- **It does not own tools mode or coding mode.** Tools mode has its own proof, one
  real tool call (`liveToolsProve`, `cmd/villa/tools_mode.go:259`), and
  `install --workspace-agent` writes it. A layout that turned it off would break
  `villa work`. Coding mode writes the coder fields and `crush.json` through its own
  swap. `layout apply` refuses while coding mode is on and names
  `villa coding-mode exit`. It does not own `backend` either: ADR-0048 leaves one.
- **The store is `layouts.json`, a `jsonstore` document** with its own schema version,
  in the shape of `evalstore` (`internal/evalstore/store.go:41`). A name is lowercase
  letters, digits and hyphens. `layout save <name>` takes the stack lock for its
  config read, so it never records a config that a swap is about to roll back, and it
  replaces an existing name and says so.
- **It is a backup entry.** One `KindFile` row in the registry
  (`internal/backup/registry.go:42`), restored verbatim. The manifest schema goes 6
  to 7 for the reason versions 5 and 6 give: an older villa would verify the member
  and then drop it (`internal/backup/manifest.go:60-72`).
- **Apply is one `stackapply.Transact` with one `Change`.** The Change resolves every
  model through the catalog, fit-checks the whole layout, pulls missing weights, and
  returns the config with the six fields replaced. A refusal there happens before
  anything is captured.
- **The fit is one calculation over the whole layout.** The primary is sized the way
  the render serves it, at the saved ctx, speculation and vision and under the live
  tools mode. Then each resident is admitted through `residentset.Admit` in saved
  order, primary first, with eviction off. Any refusal refuses the apply and names the
  model and the shortfall.
- **Apply never changes a saved value.** ADR-0024's fallback to `default_ctx` does not
  run. A layout that fit when it was saved and does not fit now is refused. If apply
  lowered `ctx`, the live config would stop matching the layout it was just given.
- **The frame learns the resident delta.** Inside the transaction, after the apply, it
  stops and removes the unit of each slot the target drops and starts each slot the
  target adds. Its rollback removes the added units, restores the dropped ones and
  restarts what ran before. The busy guard (#461) asks every slot the change stops,
  not only the served unit.
- **The resident verbs move onto the frame in the same series.** `model resident add`
  and `rm` become Changes, and `applyResidentChange`
  (`cmd/villa/model_resident.go:492-587`) is deleted. Otherwise the slot start, stop
  and rollback logic exists twice. This amends ADR-0015, which left those verbs
  outside the frame.
- **The proof covers every slot the apply started or restarted.** A new `Prove`
  binding runs `liveProve` for the primary and then the same residency protocol for
  each such slot, on the slot's service and its own port
  (`inference.HostClientOnPort`, `internal/inference/client.go:108`). A slot that is
  started and not proven could be a CPU fallback reported as a working layout.
- **`layout ls` marks a match by equality of the six fields**, with an unset
  speculation equal to `off`. Zero, one or several layouts can match.
- **Open WebUI's endpoint list is reconciled after a pass**, as the resident verbs do
  today, and a failure there warns without rolling back
  (`cmd/villa/model_resident.go:589-595`).

Two other ways to run the apply were considered and rejected.

- **Run the existing verbs in sequence under one lock.** No frame change. It is not
  atomic: a failure in the third step leaves the first two applied. `villa-llama`
  reloads once per step, and a state in between can hold the new primary beside the
  old slots.
- **Give the layout its own capture and rollback**, as `applyResidentChange` has. It
  would be the copy of the frame that ADR-0015 deleted three of.

### Naming

CONTEXT.md already defines "the stack" as the set of running services and "stack
apply" as turning a config into Quadlet units. `villa stack apply <name>` would give
that term a second meaning. The issue's own subtitle says "a whole model layout", so
the verbs are `villa layout save`, `villa layout apply` and `villa layout ls`, and
CONTEXT.md gains the term "layout".

## Consequences

- The frame every swap runs in gains steps. Its ordering suite
  (`internal/stackapply/transact_test.go`) grows, and `TestEveryStackMutationHoldsTheLock`
  loses the resident verbs as separate writers.
- The per-slot proof is new, and one of its two signals is shared. The GTT reading is
  one counter for the whole GPU, and the proof compares it with a floor computed from
  one model's weights (`cmd/villa/backend.go:198-224`). With two slots loaded the
  floor must be the sum. That reading has not been taken on hardware and is the first
  on-hardware step.
- Applying a layout can pull several models. The pulls run inside the Change, after
  the fit and before the capture, as a model swap's pull does
  (`internal/modelswap/modelswap.go:122-130`).
- The same layout can fit with tools mode off and be refused with it on, because tools
  mode raises the served ctx to the entry's `agent_ctx`
  (`cmd/villa/model.go:391-392`). The refusal says so.
- A layout names catalog ids. If `catalog_path` changes and an id disappears, apply
  refuses and names it. `ls` shows that layout as unresolvable, not as a non-match.
- A restore replaces `layouts.json` whole. A layout saved after the backup is lost.
- The gap between the two fit calculations is closed for a layout. `model swap` still
  sizes its target without the resident slots, and that needs its own issue.

## Acceptance plan

Test-first, each test red before its code.

1. Store tests: save then load round-trips the six fields, an invalid name is refused,
   a newer schema is refused, and a save over a name replaces it.
2. Frame tests in `transact_test.go`, written before the layout verb exists: an added
   slot is started, a dropped slot is stopped and its unit removed, a failed proof
   removes the added unit, restores the dropped one and restarts what ran, and a busy
   dropped slot refuses with nothing written.
3. The resident verbs pass their existing tests on the frame, and
   `applyResidentChange` is gone.
4. Change tests with a fake frame: a layout that does not fit refuses before any save,
   naming the model. A layout with an unknown id refuses. Coding mode refuses. A
   layout equal to the live config is a `NoOp`.
5. A rollback test: a failing proof restores all six fields and every unit byte for
   byte.
6. `layout ls` marks the matching layout, treats unset speculation as `off`, and
   marks an unresolvable one.
7. Backup tests: the new row round-trips, a version 6 archive still restores, and a
   version 7 archive is refused by the version 6 gate.
8. On hardware: the two-slot GTT reading first. Then save two layouts, switch between
   them and back, with `villa doctor` green after each. The run is recorded in the
   pull request.

## Questions settled

The operator answered both questions on 2026-12-05.

**1. Whether a layout owns tools mode or coding mode.** It owns neither. A layout is
the six fields and nothing else.

- Neither (chosen). Tools mode and coding mode keep their own verbs and their own
  proofs, and `layout apply` refuses while coding mode is on.
- A layout owns tools mode. One command would move between a chat arrangement and an
  agent arrangement. Rejected: it puts a second proof inside the same transaction,
  and a layout that turned tools mode off would break `villa work`.
- A layout owns coding mode. Rejected: coding mode writes the coder fields and
  `crush.json` through its own swap.

**2. The verb name.** The verbs are `villa layout save`, `villa layout apply` and
`villa layout ls`. The issue's `villa stack` is rejected for the reason given under
Naming: "the stack" and "stack apply" already have a meaning in CONTEXT.md.

Accepted on 2026-12-05 by operator approval.
