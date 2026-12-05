---
status: accepted
---

# A task mounts only the skills the operator approved by hash

A skill is a directory with a `SKILL.md`. The pinned Crush v0.101.0 lists each
skill's name and description in the system prompt and reads the full text when the
model asks for it. A skill is advertised as a procedure to follow, so it carries more
weight than a file the model happens to read.

Issue #438 has three items. Item 1 shipped in #441 and is the starting point here.

- A workspace task's `crush.json` renders `options.disabled_skills` with Crush's three
  embedded skills (`internal/agent/render.go:320-323`, `:374`).
- `villa work` refuses a workspace that holds `.agents/skills`, `.crush/skills`,
  `.claude/skills` or `.cursor/skills`, at submit and again at launch
  (`internal/workspace/workspace.go:171-217`, `cmd/villa/taskrun_live.go:114`). Crush
  adds those four directories to every session and has no switch for them.

So a task today sees no skill at all. Items 2 and 3 ask for the way back in: skills
the operator approved, and a decision on whether loading one taints the task
(ADR-0040). This ADR also records the answer #441 gave to "refuse or ignore".

Read from Crush's source at the tag:

- A skill's name is at most 64 characters of letters, digits and hyphens, and must
  equal its directory name (`internal/skills/skills.go:117-131`).
- Discovery follows symlinks (`skills.go:238-244`).
- `disabled_skills` matches by name across every discovered skill, embedded or on
  disk (`internal/skills/manager.go:186`).
- The `view` tool reads a file under a skills path without a permission request, even
  outside the working directory, and only then marks the skill loaded
  (`internal/agent/tools/view.go:135-136`, `:264-270`).

## Options: where approved skills live

### A. A villa-owned directory, for tasks only

Skills sit under `$XDG_CONFIG_HOME/villa/skills/<name>/`. `villa code` is not touched
and keeps Crush's own host directories.

- One owner and one place to approve. Nothing else writes there.
- An operator who wants one skill in `villa code` and in tasks keeps two copies.

### B. Share Crush's host directories with `villa code`

Approve skills in place under `~/.config/crush/skills`, and use that directory for
both.

- One copy serves both.
- Host Crush also reads `~/.agents/skills` and `~/.claude/skills`
  (`internal/config/load.go:1484-1494` at the tag), and other tools install skills
  there. Approved skills would change under villa often, and each change is a doctor
  WARN.
- An approval would bind tasks only. Making `villa code` honor it means writing
  `disabled_skills` into the operator's `crush.json`, which villa reports on and never
  writes over (AGENT-04).

### C. Bake skills into the task image

`villa sandbox build` copies the skills into the image, and the image digest is the
approval.

- No mount and no hash of its own. The pin covers it.
- Changing one skill means a rebuild. The build is not reproducible, so every rebuild
  is a new digest and a new effective pin (`internal/orchestrate/sandbox.go:25-29`).

## Options: whether a mounted skill taints the task

Item 3 of the issue says skill text is untrusted context, so a loaded skill should
move write and execute actions to ask. ADR-0040 was accepted after the issue was
written, and it draws the line at "a source villa knows to be outside the operator's
control". Workspace files do not taint.

### T1. An approved skill does not taint

- It follows ADR-0040's line. The operator placed the skill and approved its exact
  bytes, which is more than anyone did for a workspace file.
- `--auto` keeps its meaning for a task with skills.
- Residual: an approval records bytes, not a review. A skill the operator approved
  without reading can steer `--auto` writes inside the workspace. That is the residual
  ADR-0040 already accepts for a poisoned workspace file, with the same bound: the
  sandbox and the workspace grant.

### T2. A task with any skill mounted is tainted from launch

A new source `skill`, set before the first turn.

- It is what the issue asks for, and it needs no signal from Crush.
- Every write asks and the session grant does not cover it, for content the operator
  approved, while an unread PDF in the workspace costs nothing. With every approved
  skill mounted in every task, `--auto` would stop working on any host that has one
  skill. This option therefore also needs a per-task `--skill <name>` flag.

### T3. A task is tainted when a skill is loaded

- It taints only the tasks that used a skill.
- Crush gives no permission request for the read and marks the load after the text is
  returned. ADR-0040 requires the taint to land before the content reaches the model.
  The names and descriptions are in the system prompt from the first turn in any case.

## Decision

Option A and option T1, with these terms.

- **Skills live under `$XDG_CONFIG_HOME/villa/skills/<name>/`.** `villa code` keeps
  Crush's own host directories. It runs as the operator at an interactive prompt, and
  its `crush.json` is the operator's to edit.
- **`villa skill approve <name>` records a sha256 of the tree** in `skills.json`, a
  `jsonstore` document. The hash covers every regular file in sorted path order: its
  relative path, its executable bit and its bytes. The verb prints the file list and
  the hash it recorded. It refuses a tree that holds a symlink or a non-regular file,
  a name Crush would reject, and the names `crush-config`, `crush-hooks` and `jq`,
  which `disabled_skills` would hide. `villa skill ls` shows each directory as
  approved, changed or unapproved.
- **A launch stages what it mounts.** For each approved skill the launch copies the
  tree into a directory beside the task record, hashes the copy and compares it with
  the record. A match stays. A mismatch is removed from the staged set and named in
  the task log. The staged directory is bind-mounted read-only at `/skills`. A bind
  mount shows the host's later edits, and `:ro` stops only the guest, so the hash is
  taken over the bytes that are mounted.
- **The render names the mount only when it exists.** `SandboxRunInput` gains the
  staged path, `RenderSandboxRun` adds the one `--volume`, and the bridge passes the
  in-VM path to `RenderSandbox`, which sets `options.skills_paths`. With no approved
  skill, the launch arguments and `crush.json` are byte-identical to today's.
  `disabled_skills` still names the three embedded skills.
- **The task record lists what was mounted.** A `skills` field, each entry a name and
  the sha256 villa read, appended above `schema`. The record schema goes 4 to 5
  (`internal/taskstore/taskstore.go:20-25`).
- **A changed skill is a doctor WARN and is not mounted.** The finding names the skill
  and `villa skill approve <name>`. Doctor reads and never writes.
- **The workspace refusal stays.** Ignoring project skills would mean listing their
  names in `disabled_skills`, from villa's own parse of files the guest parses again
  under a different mount. A name the two disagree on gets through. Refusing does not
  depend on a parse.
- **No audit queue.** A recorded hash cannot drift, so a second review would ask the
  same operator about the same bytes. Nothing in villa polls. The check runs at launch
  and in doctor.
- **An approved skill does not taint.** `approval.Taint` keeps `web` as its only
  source, and ADR-0040 is not amended. A research task mounts no skill: it has no
  sandbox.

## Consequences

- A task with approved skills sees their names and descriptions in every system
  prompt. On a local model each one costs context.
- Reading a skill never reaches the approval table. Crush skips the permission request
  for a skills path. The mount is read-only and every file in it matched its hash.
- A script that ships in a skill asks before it runs, in both modes. Auto mode allows
  `python3` only when every path argument is inside the workspace
  (`internal/approval/approval.go:229-257`), and `/skills` is outside it.
- The staged copy stays beside the task record, as the log does. It is the text the
  task was given.
- `skills.json` and the skills directory are not backup entries. After a restore the
  operator copies the skills back and approves them again.
- CONTEXT.md gains the term "approved skill". Section 3.3 of
  `docs/spec/v1.11-workspace-agent.md` gains a second amendment when the mount is
  built, as its first amendment landed with #441.

## Acceptance plan

Test-first, each test red before its code.

1. Hash tests: the same tree gives the same hash, and a changed byte, a renamed file
   and a flipped executable bit each change it.
2. Approve tests: a symlink, a non-regular file, a name that differs from the
   directory, a name over 64 characters and each embedded name are refused, with the
   path or the name in the message.
3. Launch tests with a fake filesystem: an approved skill is staged and mounted, a
   skill whose bytes changed is not mounted and is named in the task log, and an edit
   to the source directory after staging does not change the staged bytes.
4. Render tests: with a staged path the launch arguments carry the read-only volume
   and `crush.json` carries `skills_paths`. With none, both are byte-identical to the
   current output.
5. Record tests: `skills` round-trips, a schema 4 record loads with no skills, and the
   `--json` golden file is refrozen with the new field.
6. Doctor tests: a changed skill is a WARN naming it, an unreadable directory is a
   typed-Unknown WARN, and no skills directory is no finding.
7. `TestWorkspaceHoldingProjectSkillsIsRefusedAtSubmit` and
   `TestLiveRenderSandboxArgsRefusesAWorkspaceWithProjectSkills` still pass.
8. On hardware: one `villa work` task that loads an approved skill and follows it, and
   one where the skill was edited after approval and is absent from the task. Both are
   recorded in the pull request.

## Questions settled

**Whether an approved skill taints the task.** Item 3 of the issue says it does. The
operator answered on 2026-12-05 that it does not.

- T1, an approved skill does not taint (chosen). ADR-0040 taints only a source
  outside the operator's control, and the operator placed the skill and approved its
  exact bytes. ADR-0040 is not amended.
- T2, a task with any skill mounted is tainted from launch. Rejected. It would have
  changed three things: `approval.TaintSkill` would join the closed set as an
  amendment to ADR-0040, the runner would set it before the bridge starts, and
  `villa work` would gain `--skill <name>` so that only a task that names a skill
  pays for it.
- T3, a task is tainted when a skill is loaded. Rejected: Crush marks the load after
  the text is returned, and ADR-0040 requires the taint to land before the content
  reaches the model.

Accepted on 2026-12-05 by operator approval.

## Implementation notes

Recorded on 2026-12-05, after #525 built this ADR for v1.24. The decision stands. These
are the places the build departs from the text above or goes beyond it.

- **`villa skill revoke <name>` is an added verb.** It removes one approval, prints what
  it removed, refuses a name with no approval, and leaves the directory alone. Reason:
  after an approved skill's directory was deleted, `skill ls` read `missing` and doctor
  stayed at WARN, and only a hand edit of `skills.json` cleared it.
- **`skill ls` has six verdicts, and `--json`.** The text lists approved, changed and
  unapproved. The build adds `missing` (an approval whose directory is gone),
  `unreadable` and `refused`. A refused directory is one whose name or tree `approve`
  would reject, shown with the reason and with no suggestion to approve it. Reason:
  `ls` suggested approving `jq`, which `approve` refuses, and doctor warned on a
  never-approved tree it could not hash. `--json` emits the rows as a schema 1 document.
- **A hand-edited name in `skills.json` is skipped at launch.** `skill.Stage` runs
  `ValidName` on every name before any path is built from it, and the task log names
  the skipped entry. Reason: review found that a name such as `../..` reached the
  staging paths unchecked, and the discard of a failed stage would then have removed
  the data root. The on-hardware check of this ran against a throwaway copy of the
  config and data roots, not the live ones.
- **A guest path under `/skills` maps to the staged copy.** The observations (ADR-0047)
  and the grounding audit's sources read such a path from the copy the task was given.
  A guest path outside the workspace and the skills mount is recorded as its absolute
  guest path and is unobserved. Reason: the runner trimmed only `/workspace`, so the
  audit resolved `/skills/<name>/SKILL.md` against the workspace and read a decoy file
  placed there. The skill text is now an audit source.
- **`approve` refuses a missing `SKILL.md`.** The text lists the refusal of a name that
  differs from the directory. The build also refuses a directory with no readable
  `SKILL.md` and one whose frontmatter has no `name`.
- **A staging error refuses the task** before the sandbox starts. The alternative was to
  launch without skills the operator expects.
- **Doctor's finding is emitted only with the workspace agent on.** It is a PASS row
  when every approved skill matches, a WARN for a changed or missing one, and a
  typed-Unknown WARN for an unreadable one. `villa task show` prints one `skill` line
  per mounted skill.
- **Measured residual:** the mount does not make the model read it. With a decoy at
  `skills/<name>/SKILL.md` in the workspace and an instruction that named the skill and
  gave no path, the model read the decoy, and the document did not carry the approved
  skill's marker. With an instruction that did not name the skill at all, the model
  wrote its file without reading the skill. The step 8 run and its re-check are in
  #525.
