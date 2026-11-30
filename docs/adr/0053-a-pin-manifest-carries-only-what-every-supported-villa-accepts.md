---
status: accepted
---

# A pin manifest carries only what every supported villa accepts

Every villa from v1.11 on fetches one manifest, `releases/latest/download/pins.json`,
and nothing in it names the binaries it is for. Two things follow (#445). A binary
refuses the whole document over one component its table lacks
(`manifest.CheckAllowlist`), so a manifest built from today's table reads as REJECT
on every host older than its newest component. And a pin that needs a newer render
is offered to binaries without that render: Crush v0.101.0 added four subagent
tools, and only the release carrying #436 disables them in the sandbox, yet v1.11
to v1.19 would accept and install it.

Three options were on the table: a `min_villa` field the old binaries would have to
tolerate (they refuse unknown fields today), a manifest per release fetched by the
binary's own tag, or keeping the one manifest to what every supported binary
accepts. The operator chose the last on 2026-11-30. It needs no change to any
shipped binary, and serial 3 (2026-11-28) was already built that way by hand.

## Decision

- **The common-subset rule.** A published manifest names only components every
  supported villa knows, with values every supported villa can run under the render
  it has. A pin whose value changed together with villa's render, and a new
  component, never go in a manifest. They reach hosts only through a villa release,
  in its compiled-in table.
- **The tool holds it.** `villa-manifest-sign build` requires `--from`, the previous
  serial's published `pins.json`, and emits exactly its components. A pin moves only
  when named with `--move`, which takes this build's vetted row and refuses a
  component the base does not name. A base component this build no longer names is
  dropped, since this build's hosts would refuse it. The serial must be above the
  base's. Plain `build` (the whole compiled-in table) is removed: the first manifest
  is published, so nothing needs it.
- **Moving a pin stays a judgment.** The tool cannot tell a render-dependent value
  from a plain re-vet. It carries the base by default and prints a `kept` line for
  each pin this build vets differently, so a releaser who moves one does so by name.

## Consequences

- The manifest's component set only shrinks. Growing it back needs a declared
  oldest supported villa, which does not exist yet; until it does, new components
  are pinned only by releases.
- An older host keeps the last manifest value for a render-dependent component (Crush
  v0.93.1 for now), while a host on the newer release runs its table's pin and
  reports the manifest value as `manifest_behind` (#440).
- `docs/RELEASING.md` step 5 is the procedure, and
  `TestBuildFromNeverAddsAComponentTheBaseDoesNotName` and
  `TestBuildFromRefusesASerialNotAboveTheBase` in `cmd/villa-manifest-sign` hold it.
