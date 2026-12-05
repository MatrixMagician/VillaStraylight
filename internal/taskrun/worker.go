package taskrun

// worker.go is the one goroutine that drives a task through the bridge. It
// keeps a shadow of the record (files, approvals, harness) ahead of disk,
// because the store's arbiter has no running → running edge for a mid-run
// append; the shadow is written into every Transition's mutate, so disk
// catches up at the next state change and subscribers see it live.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/MatrixMagician/VillaStraylight/internal/approval"
	"github.com/MatrixMagician/VillaStraylight/internal/crushapi"
	"github.com/MatrixMagician/VillaStraylight/internal/grounding"
	"github.com/MatrixMagician/VillaStraylight/internal/orchestrate"
	"github.com/MatrixMagician/VillaStraylight/internal/taskstore"
)

func (r *Runner) work() {
	for {
		select {
		case <-r.stop:
			return
		default:
		}
		r.mu.Lock()
		if len(r.queue) == 0 {
			r.mu.Unlock()
			select {
			case <-r.wake:
			case <-r.stop:
				return
			}
			continue
		}
		a := &active{id: r.queue[0], answers: make(chan answer, 1), cancel: make(chan struct{}, 1)}
		r.queue = r.queue[1:]
		r.current = a
		r.mu.Unlock()

		r.run(a)

		r.mu.Lock()
		r.current = nil
		r.mu.Unlock()
	}
}

// job is the worker's per-task state.
type job struct {
	r            *Runner
	a            *active
	t            taskstore.Task
	sessionAllow bool
	pending      int
	pendingID    string
	runComplete  bool
	filesRead    []string
	seen         map[string]bool
	// skillsDir is the staged skills directory this launch mounted at /skills, empty
	// when none was; the host side of a guest path under the mount (readGuest).
	skillsDir string
}

func (r *Runner) run(a *active) {
	t, err := r.d.Store.Load(a.id)
	if err != nil || t.State != taskstore.Queued {
		return
	}
	if t.IsResearch() {
		r.runResearch(a, t)
		return
	}
	j := &job{r: r, a: a, t: t, seen: map[string]bool{}, pending: -1}
	// A per-job cancellable context, not context.Background(): Cancel and
	// Close both cancel it (active.ctxCancel), so a cancel reaches the
	// grounding audit even while it is the frame running, not the main select
	// loop that reads a.cancel (#233).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.mu.Lock()
	a.ctxCancel = cancel
	r.mu.Unlock()

	cfg, err := r.d.LoadConfig()
	if err != nil {
		j.finish(taskstore.Refused, "refused: load config: "+err.Error())
		return
	}
	staging, err := r.stageSkills(j.t.ID)
	if err != nil {
		j.finish(taskstore.Refused, "refused: could not stage the approved skills: "+err.Error())
		return
	}
	for _, s := range staging.Skipped {
		j.narrate("skill not mounted: " + s)
	}
	args, err := r.d.RenderArgs(cfg, j.t.Workspace, j.t.ID, staging.Dir)
	if err != nil {
		j.finish(taskstore.Refused, "refused: "+err.Error())
		return
	}
	b, err := r.d.Launch(ctx, args)
	if err != nil {
		j.finish(taskstore.Refused, "refused: the sandbox could not start: "+err.Error())
		return
	}
	// What the task was given is recorded only once the sandbox exists, so a
	// refusal before launch never claims a skill it did not mount.
	j.t.Skills = staging.Mounted
	j.skillsDir = staging.Dir
	for _, s := range staging.Mounted {
		j.narrate("skill mounted: " + s.Name + " (sha256 " + s.SHA256 + ")")
	}

	if !j.awaitReady(b) {
		return
	}

	if err := b.Send(crushapi.Command{Kind: crushapi.CmdPrompt, Prompt: j.t.Instruction + "\n\n" + grounding.CitationInstruction()}); err != nil {
		_ = b.Kill()
		j.finish(taskstore.Failed, "failed: could not send the instruction: "+err.Error())
		return
	}

	for {
		select {
		case <-a.cancel:
			j.killAndCancel(b)
			return
		case ans := <-a.answers:
			j.answerPending(b, ans)
		case ev, ok := <-b.Events():
			if !ok {
				j.settle(ctx, b)
				return
			}
			j.logHarness(ev)
			switch ev.Kind {
			case crushapi.KindPermissionRequest:
				if ev.Permission != nil {
					j.decide(b, *ev.Permission)
				}
			case crushapi.KindFile:
				switch {
				case ev.File == nil:
				case ev.File.Op == crushapi.FileOpDeleted:
					j.narrate("the harness dropped its history record of " + guestRel(ev.File.Path) + "; not a write")
				default:
					j.addFile(ev.File.Path)
				}
			case crushapi.KindRunComplete:
				j.runComplete = true
				j.narrate("run complete")
			case crushapi.KindFilesRead:
				j.filesRead = ev.Files
			case crushapi.KindBridgeError:
				j.narrate("bridge: " + ev.Error)
			}
		}
	}
}

// awaitReady reads until bridge_ready, moving the record to running. Anything
// before that is a refusal (spec §3.2), cancel included.
func (j *job) awaitReady(b Bridge) bool {
	for {
		select {
		case <-j.a.cancel:
			j.killAndCancel(b)
			return false
		case ev, ok := <-b.Events():
			if !ok {
				err := b.Wait()
				j.finish(taskstore.Refused, "refused: the bridge exited before it was ready: "+errText(err))
				return false
			}
			j.logHarness(ev)
			switch ev.Kind {
			case crushapi.KindBridgeReady:
				j.t.Harness = taskstore.Harness{Name: "crush", Version: ev.Version}
				started := stamp(j.r.d.Now())
				j.transition(taskstore.Running, func(t *taskstore.Task) { t.StartedAt = started })
				return true
			case crushapi.KindBridgeError:
				j.r.track(func() { _ = b.Wait() })
				j.finish(taskstore.Refused, "refused: "+ev.Error)
				return false
			}
		}
	}
}

// settle runs after the event stream ends: a run that never completed failed,
// a completed one is audited.
func (j *job) settle(ctx context.Context, b Bridge) {
	err := b.Wait()
	if !j.runComplete {
		j.finish(taskstore.Failed, "failed: the sandbox exited before the run completed: "+errText(err))
		return
	}
	if err != nil {
		j.narrate("the sandbox exited with an error after completing: " + err.Error())
	}
	j.audit(ctx, j.observe())
}

// killAndCancel ends a task the cancel channel woke. Close uses the same
// channel, so which word the record ends on comes off the active flag.
func (j *job) killAndCancel(b Bridge) {
	err := b.Kill()
	if err != nil {
		j.narrate("kill failed: " + err.Error())
		// Retry by container name (#235): a failed Kill must not be recorded
		// as cancelled while the VM may still be running.
		if retryErr := j.r.d.KillByName(orchestrate.SandboxContainerName(j.t.ID)); retryErr != nil {
			j.narrate("kill by name also failed: " + retryErr.Error())
		}
	}
	// Wait synchronously either way: the worker holds this task's slot, and
	// the next queued task cannot launch, until the sandbox is actually
	// confirmed gone (#235).
	if waitErr := b.Wait(); waitErr != nil && err != nil {
		j.narrate("the sandbox may still be running: " + waitErr.Error())
	}
	j.finishAfterCancel()
}

// finishAfterCancel ends the task on whichever cancellation word applies:
// interrupted for a stopping service, cancelled for the operator. Shared by
// killAndCancel and audit, so a cancel that lands mid-audit ends the same way
// as one the main select loop caught directly (#233).
func (j *job) finishAfterCancel() {
	j.r.mu.Lock()
	interrupted := j.a.interrupted
	j.r.mu.Unlock()
	if interrupted {
		j.finish(taskstore.Interrupted, "interrupted: the dashboard service is stopping")
		return
	}
	j.finish(taskstore.Cancelled, "cancelled")
}

// taint is the task's taint as the store holds it now, not as the job last
// saw it: Runner.Taint is called from outside the worker, and a decision made
// from a stale copy would answer a tainted task as clean. If the record cannot
// be read, the job's last copy stands; the next transition fails on the same
// read and ends the task.
func (j *job) taint() approval.Taint {
	t, err := j.r.d.Store.Load(j.t.ID)
	if err != nil {
		return j.t.Taint
	}
	return t.Taint
}

// decide answers one permission request from the table, the session grant, or
// by parking the task for the operator.
func (j *job) decide(b Bridge, p crushapi.PermissionRequest) {
	req := approval.Request{
		Action:    approval.Action(p.Action),
		Tool:      p.Tool,
		Path:      p.Path,
		Command:   commandParam(p.Params),
		Workspace: strings.TrimSuffix(guestWorkspace, "/"),
	}
	what := p.Action + " " + p.Tool
	if p.Path != "" {
		what += " " + guestRel(p.Path)
	}
	if req.Command != "" {
		what += ": " + req.Command
	}
	taint := j.taint()
	decision := approval.Decide(approval.Mode(j.t.Mode), taint, req)
	if decision == approval.Ask && j.pending >= 0 {
		// A second ask while one is already parked must never overwrite the
		// pending slot: the operator's answer to what the screen shows would
		// then land on the wrong grant (#229). Deny it outright; the model
		// can retry once the first is answered.
		j.grant(b, p.ID, crushapi.Deny)
		j.narrate("denied: another approval is already parked: " + what)
		return
	}
	// An "all" answer never auto-grants a deletion (GHSA-mmp6): the session
	// shortcut is skipped for it, so it falls through to the switch's Ask
	// case below and parks for the operator like any other execute. It does
	// not cover a tainted task either: the grant was given before the content
	// that tainted the task was read (ADR-0040).
	if decision == approval.Ask && j.sessionAllow && !taint.Tainted() && !approval.IsDeletion(req.Command) {
		now := stamp(j.r.d.Now())
		j.t.Approvals = append(j.t.Approvals, taskstore.Approval{
			Seq: len(j.t.Approvals) + 1, Tool: p.Tool, Action: p.Action, Path: guestRel(p.Path), Command: req.Command,
			AskedAt: now, Answer: string(crushapi.Allow), AnsweredAt: now, By: "session",
		})
		j.grant(b, p.ID, crushapi.Allow)
		j.narrate("allowed by the session grant: " + what)
		return
	}
	switch decision {
	case approval.Allow:
		j.grant(b, p.ID, crushapi.Allow)
		j.narrate("allowed: " + what)
	case approval.Deny:
		j.grant(b, p.ID, crushapi.Deny)
		j.narrate("denied by policy: " + what)
	case approval.Ask:
		j.t.Approvals = append(j.t.Approvals, taskstore.Approval{
			Seq: len(j.t.Approvals) + 1, Tool: p.Tool, Action: p.Action, Path: guestRel(p.Path), Command: req.Command,
			AskedAt: stamp(j.r.d.Now()),
		})
		j.pending = len(j.t.Approvals) - 1
		j.pendingID = p.ID
		// Answerable before the record says awaiting, never after: an operator
		// who reads awaiting_approval from the record must not get ErrNotAwaiting.
		j.r.mu.Lock()
		j.a.awaiting = true
		j.r.mu.Unlock()
		j.transition(taskstore.AwaitingApproval, nil)
		j.narrate(fmt.Sprintf("awaiting approval #%d: %s", j.pending+1, what))
	}
}

// answerPending records the operator's answer, forwards it, and resumes.
func (j *job) answerPending(b Bridge, ans answer) {
	if j.pending < 0 {
		return
	}
	row := &j.t.Approvals[j.pending]
	row.Answer = string(ans.grant)
	row.AnsweredAt = stamp(j.r.d.Now())
	row.By = ans.by
	if ans.grant == crushapi.AllowSession {
		j.sessionAllow = true
	}
	j.grant(b, j.pendingID, ans.grant)
	j.pending = -1
	j.transition(taskstore.Running, nil)
	j.narrate(fmt.Sprintf("approval #%d answered %s by %s", len(j.t.Approvals), ans.grant, ans.by))
}

func (j *job) grant(b Bridge, permissionID string, g crushapi.GrantAnswer) {
	if err := b.Send(crushapi.Command{Kind: crushapi.CmdGrant, PermissionID: permissionID, Answer: g}); err != nil {
		j.narrate("could not answer permission " + permissionID + ": " + err.Error())
	}
}

func (j *job) addFile(guestPath string) {
	rel := guestRel(guestPath)
	action := "modified"
	if !j.seen[rel] {
		j.seen[rel] = true
		action = "created"
	}
	j.t.Files = append(j.t.Files, taskstore.FileEvent{Path: rel, Action: action})
	j.narrate(action + " " + rel)
}

// observe reads each distinct reported path once after the run (ADR-0047) and
// records what it found. It returns the bytes of the present paths, which the
// audit reads instead of the disk, so the audited document is the hashed one.
// Only a not-exist error is absence; any other failure is unobserved.
func (j *job) observe() map[string][]byte {
	contents := map[string][]byte{}
	done := map[string]bool{}
	for _, f := range j.t.Files {
		if done[f.Path] {
			continue
		}
		done[f.Path] = true
		data, err := j.readGuest(f.Path)
		o := taskstore.Observation{Path: f.Path, ObservedAt: stamp(j.r.d.Now())}
		switch {
		case err == nil:
			size := int64(len(data))
			sum := sha256.Sum256(data)
			o.State, o.Size, o.SHA256 = taskstore.ObservedPresent, &size, hex.EncodeToString(sum[:])
			contents[f.Path] = data
			j.narrate(fmt.Sprintf("observed %s: %d bytes, sha256 %s", f.Path, size, o.SHA256))
		case errors.Is(err, fs.ErrNotExist):
			o.State = taskstore.ObservedAbsent
			j.narrate("absent after the run: " + f.Path)
		default:
			o.State, o.Error = taskstore.Unobserved, err.Error()
			j.narrate("unobserved " + f.Path + ": " + err.Error())
		}
		j.t.Observations = append(j.t.Observations, o)
	}
	return contents
}

// audit runs the grounding second pass (spec §6) over every observed document,
// the sources being what the session read minus the document itself. An
// absent path has no document and flags on its own; checked:false, an audit
// error or any unsupported claim flags too.
func (j *job) audit(ctx context.Context, contents map[string][]byte) {
	var sources []grounding.Source
	for _, p := range j.filesRead {
		rel := guestRel(p)
		if j.seen[rel] {
			continue
		}
		data, err := j.readGuest(rel)
		if err != nil {
			j.narrate("audit source unreadable: " + rel + ": " + err.Error())
			continue
		}
		sources = append(sources, grounding.Source{Path: rel, Content: string(data)})
	}

	g := taskstore.Grounding{Checked: true, Documents: []taskstore.GroundingDocument{}}
	flagged := false
	var absent []string
	for _, o := range j.t.Observations {
		var rep grounding.DocumentReport
		switch o.State {
		case taskstore.ObservedAbsent:
			absent = append(absent, o.Path)
			continue
		case taskstore.ObservedPresent:
			rep = j.r.d.Audit(ctx, grounding.Document{Path: o.Path, Content: string(contents[o.Path])}, sources)
		default:
			rep = grounding.DocumentReport{Path: o.Path, Err: o.Error}
		}
		doc := taskstore.GroundingDocument{Path: o.Path, Claims: rep.Claims, Unsupported: []taskstore.Unsupported{}}
		for _, u := range rep.Unsupported {
			doc.Unsupported = append(doc.Unsupported, taskstore.Unsupported{Claim: u.Claim, Reason: u.Reason})
		}
		g.Documents = append(g.Documents, doc)
		if !rep.Checked {
			g.Checked = false
			flagged = true
			j.narrate("audit could not run for " + o.Path + ": " + rep.Err)
			continue
		}
		if rep.Err != "" || len(rep.Unsupported) > 0 {
			flagged = true
		}
		line := fmt.Sprintf("audit %s: %d claims, %d unsupported", o.Path, rep.Claims, len(rep.Unsupported))
		if rep.Err != "" {
			line += " (" + rep.Err + ")"
		}
		j.narrate(line)
	}
	// Check cancellation after the audit, before choosing the terminal state
	// (#233): a cancel or Close during an uncancellable-looking audit call
	// must never be silently ignored and end the record done anyway.
	if ctx.Err() != nil {
		j.finishAfterCancel()
		return
	}
	j.t.Grounding = g
	var reasons []string
	if len(absent) > 0 {
		reasons = append(reasons, "reported written but absent after the run: "+strings.Join(absent, ", "))
	}
	if flagged {
		reasons = append(reasons, "the audit found claims it could not support; the document is left as written")
	}
	if len(reasons) > 0 {
		j.finish(taskstore.Flagged, "flagged: "+strings.Join(reasons, "; "))
		return
	}
	j.finish(taskstore.Done, "done")
}

// transition writes the shadow into the record under a legal edge. A refused
// edge is a bug; it is logged and the task failed rather than left inconsistent.
func (j *job) transition(to taskstore.State, extra func(*taskstore.Task)) {
	t, err := j.r.d.Store.Transition(j.t.ID, to, func(t *taskstore.Task) {
		t.Harness = j.t.Harness
		t.Files = j.t.Files
		t.Approvals = j.t.Approvals
		t.Grounding = j.t.Grounding
		t.Observations = j.t.Observations
		t.Research = j.t.Research
		t.Skills = j.t.Skills
		if extra != nil {
			extra(t)
		}
	})
	if err != nil {
		j.narrate("bug: " + err.Error())
		if to != taskstore.Failed {
			j.finish(taskstore.Failed, "failed: an illegal state transition was attempted")
		}
		return
	}
	j.t = t
	j.r.narrate(&j.t, KindState, string(to))
}

func (j *job) finish(to taskstore.State, text string) {
	// The reason lands in the log before the terminal state lands in the record,
	// so a reader that polls the record never sees a verdict without its why.
	j.narrate(text)
	finished := stamp(j.r.d.Now())
	t, err := j.r.d.Store.Transition(j.t.ID, to, func(t *taskstore.Task) {
		t.Harness = j.t.Harness
		t.Files = j.t.Files
		t.Approvals = j.t.Approvals
		t.Grounding = j.t.Grounding
		t.Observations = j.t.Observations
		t.Research = j.t.Research
		t.Skills = j.t.Skills
		t.FinishedAt = finished
	})
	if err != nil {
		j.narrate("bug: " + err.Error())
		if to != taskstore.Failed {
			j.finish(taskstore.Failed, "failed: an illegal state transition was attempted")
			return
		}
		j.r.closeSubs(j.t.ID)
		return
	}
	j.t = t
	j.r.release()
	j.r.narrate(&j.t, KindState, string(to))
	j.r.closeSubs(j.t.ID)
}

// release drops the finished job so current is non-nil only while the record
// is non-terminal. It runs before the state narration, which is a store write
// of its own: the record must not be answerable as live while that lands.
func (r *Runner) release() {
	r.mu.Lock()
	r.current = nil
	r.mu.Unlock()
}

func (j *job) narrate(text string) { j.r.narrate(&j.t, KindNarration, text) }

// logHarness appends the harness event verbatim so the log is the transcript
// that survives the sandbox (spec §3.2).
func (j *job) logHarness(ev crushapi.Event) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	_ = j.r.d.Store.AppendLog(j.t.ID, taskstore.LogEvent{At: j.r.d.Now(), Kind: "harness", Raw: raw})
}

// commandParam lifts the bash tool's command out of the permission params.
func commandParam(params json.RawMessage) string {
	var p struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(params, &p)
	return p.Command
}

// guestRel turns a sandbox path into the name the record carries: workspace-
// relative for a path under the grant, the cleaned absolute guest path for
// anything else (the skills mount, /tmp). A recorded name that starts with "/"
// is therefore never a workspace path, and readGuest relies on that.
func guestRel(guestPath string) string {
	p := path.Clean(guestPath)
	if rel, ok := strings.CutPrefix(p, guestWorkspace); ok {
		return rel
	}
	return p
}

// readGuest reads one recorded name from the host side of the mount it names
// (ADR-0047, ADR-0051). A workspace-relative name is read from the workspace. A
// name under the skills mount is read from the task's STAGED copy, the bytes the
// task was given, and never from the workspace. A name under neither root has
// no host file villa can vouch for, so it is an error, not an absence.
func (j *job) readGuest(name string) ([]byte, error) {
	if !strings.HasPrefix(name, "/") {
		return j.r.d.ReadFile(j.t.Workspace, name)
	}
	if rel, ok := strings.CutPrefix(name, orchestrate.SandboxSkillsMount+"/"); ok {
		if j.skillsDir == "" {
			return nil, fmt.Errorf("no skills were mounted into this task: %w", fs.ErrNotExist)
		}
		return j.r.d.ReadFile(j.skillsDir, rel)
	}
	return nil, fmt.Errorf("%s is outside the workspace and the skills mount; not read", name)
}

func errText(err error) string {
	if err == nil {
		return "no error reported"
	}
	return err.Error()
}
