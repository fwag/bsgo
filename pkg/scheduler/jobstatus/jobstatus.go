// Package jobstatus turns the bsgo.status messages of workers into build
// state rows, and integrates the binaries of successful jobs into the build
// repository before the success becomes visible. The checker owns every other
// state transition; this is the only writer of dispatching, building, signing, finished,
// succeeded and failed.
//
// Projects that sign their RPMs take a detour: a successful job goes to state
// signing and is sent to the signer; the signer's answer (job-signed) makes it
// finished, integrates the signed binaries and then marks it succeeded.
package jobstatus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
	"github.com/openSUSE/bsgo/pkg/signing"
	"github.com/openSUSE/bsgo/pkg/storage"
)

// Message is the subset of a bsgo.status message the handler needs.
type Message struct {
	JobID        string             `json:"job_id"`
	Project      string             `json:"project"`
	Package      string             `json:"package"`
	Target       string             `json:"target"`
	Architecture string             `json:"architecture"`
	Phase        string             `json:"phase"`
	Reason       string             `json:"reason"`
	ExitCode     *int               `json:"exit_code"`
	SourceCommit string             `json:"source_commit"`
	Meta         string             `json:"meta"`
	Artifacts    []indexer.Artifact `json:"artifacts"`
	// GenBuildReqs is the _generated_buildreqs file of a GENBUILDREQS job.
	GenBuildReqs string `json:"genbuildreqs"`
	// FollowupStep is the follow-up step (from 1) a SUCCEEDED message of a
	// follow-up build reports; 0 for a first-phase build.
	FollowupStep int `json:"followup_step,omitempty"`
}

// Store is the build state table; storage.Store satisfies it.
type Store interface {
	GetBuildState(ctx context.Context, project, repo, arch, pkg, flavor string) (*storage.PackageBuildState, error)
	UpsertBuildState(ctx context.Context, st *storage.PackageBuildState) error
	SetGenBuildReqs(ctx context.Context, g *storage.GenBuildReqs) error
}

// Integrator replaces a unit's binaries in the build repository.
type Integrator interface {
	Integrate(ctx context.Context, f indexer.Finished) (bool, error)
}

// Dirtier marks a prpa for a new checker pass.
type Dirtier interface {
	JobFinished(ctx context.Context, p buildrepo.Prpa) error
}

// Signing routes successful jobs through the signing stage.
type Signing interface {
	// Enabled reports whether the RPMs of project are signed.
	Enabled(ctx context.Context, project string) (bool, error)
	// Request sends the job to the signer (job-finished message).
	Request(ctx context.Context, j signing.Job) error
}

// Followups starts the follow-up build of a job after its rsasign archives
// were signed (plan 07).
type Followups interface {
	// Enqueue publishes the follow-up job described by the signing answer j
	// (j.Followup is set, j.Artifacts list the staged files) and hands it to
	// the dispatcher.
	Enqueue(ctx context.Context, j signing.Job) error
}

// Handler processes status messages.
type Handler struct {
	Store      Store
	Integrator Integrator
	Dirty      Dirtier
	// Signing is nil when no signing stage runs: successful jobs are then
	// integrated directly.
	Signing Signing
	// Allow and Followups switch on follow-up builds (bsgo-server
	// --sign-followup): results with rsasign archives of a unit Allow permits
	// are signed and built again. Without both (and Signing) every result is
	// integrated as it is built.
	Allow     *signing.AllowList
	Followups Followups

	locks unitLocks
}

// followupsOn reports whether follow-up builds are enabled.
func (h *Handler) followupsOn() bool {
	return h.Allow != nil && h.Followups != nil && h.Signing != nil
}

// unitLocks serializes the handling of the messages of one build unit. The
// server handles messages concurrently, and the dispatcher's DISPATCHING and
// the worker's BUILDING arrive within the same millisecond: without the lock
// both read the row as scheduled and the last writer wins, which could leave
// a running build recorded as dispatching.
type unitLocks struct {
	mu sync.Mutex
	m  map[string]*unitLock
}

type unitLock struct {
	mu   sync.Mutex
	refs int
}

// lock blocks until the unit key is free and returns the function releasing it.
func (u *unitLocks) lock(key string) func() {
	u.mu.Lock()
	if u.m == nil {
		u.m = make(map[string]*unitLock)
	}
	l := u.m[key]
	if l == nil {
		l = &unitLock{}
		u.m[key] = l
	}
	l.refs++
	u.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		u.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(u.m, key)
		}
		u.mu.Unlock()
	}
}

// Handle processes one raw status message. Messages that do not concern the
// build state (other phases, unknown units, superseded jobs) are ignored.
func (h *Handler) Handle(ctx context.Context, data []byte) error {
	var m Message
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("malformed status message: %w", err)
	}
	if !relevant(m.Phase) || m.Project == "" || m.Package == "" {
		return nil
	}
	if m.Target == "" || m.Architecture == "" {
		return fmt.Errorf("status of job %s (%s) lacks target or architecture", m.JobID, m.Phase)
	}
	p := buildrepo.Prpa{Project: m.Project, Repo: m.Target, Arch: m.Architecture}
	pkg, flavor := buildrepo.SplitUnit(m.Package)
	defer h.locks.lock(p.Project + "/" + p.Repo + "/" + p.Arch + "/" + m.Package)()
	cur, err := h.Store.GetBuildState(ctx, p.Project, p.Repo, p.Arch, pkg, flavor)
	if errors.Is(err, storage.ErrNotFound) {
		return nil // not a job of the checker
	}
	if err != nil {
		return fmt.Errorf("read build state of %s/%s: %w", p, m.Package, err)
	}
	if cur.JobID != "" && cur.JobID != m.JobID {
		return nil // superseded job
	}
	if lostJob(m.Phase) && !inFlight(cur.State) {
		return nil // the checker already moved the unit on
	}
	if cur.JobID == m.JobID && regresses(m.Phase, cur.State) {
		return nil // a late or reordered message of the same job
	}
	row, fu := h.nextRow(ctx, &m, p, pkg, flavor)
	if err := h.Store.UpsertBuildState(ctx, row); err != nil {
		return fmt.Errorf("store build state of %s/%s: %w", p, m.Package, err)
	}
	switch row.State {
	case storage.StateSigning:
		return h.requestSigning(ctx, &m, p, pkg, flavor, fu)
	case storage.StateScheduled:
		if m.Phase == "ABORTED" {
			// The dispatch queue forgot the job: a pass sends it again.
			return h.Dirty.JobFinished(ctx, p)
		}
		return nil
	case storage.StateDispatching, storage.StateBuilding:
		return nil
	}
	return h.Dirty.JobFinished(ctx, p)
}

// regresses reports whether a DISPATCHING or BUILDING message of the job the
// row already tracks would move the row backwards: the worker's start can
// overtake the dispatcher's message, and neither may undo a finished job.
func regresses(phase, state string) bool {
	switch phase {
	case "DISPATCHING":
		return state != storage.StateScheduled && state != storage.StateDispatching
	case "BUILDING":
		return !inFlight(state)
	}
	return false
}

// lostJob reports whether the phase says the job did not run to an end.
func lostJob(phase string) bool { return phase == "ABORTED" || phase == "REQUEUED" }

// inFlight reports whether the dispatcher or a worker may still hold the job.
func inFlight(state string) bool {
	switch state {
	case storage.StateScheduled, storage.StateDispatching, storage.StateBuilding:
		return true
	}
	return false
}

func relevant(phase string) bool {
	switch phase {
	case "DISPATCHING", "BUILDING", "SUCCEEDED", "FAILED", "ABORTED", "REQUEUED", v1.PhaseGenBuildReqs:
		return true
	}
	return false
}

// nextRow returns the row a message makes. For a SUCCEEDED result that goes to
// the signing stage in rsasign mode it also returns the follow-up to ask for.
func (h *Handler) nextRow(ctx context.Context, m *Message, p buildrepo.Prpa, pkg, flavor string) (*storage.PackageBuildState, *signing.Followup) {
	row := rowOf(p, pkg, flavor, m.JobID)
	var fu *signing.Followup
	switch m.Phase {
	case "DISPATCHING":
		// The dispatcher handed the job to a worker that has not started it.
		row.State = storage.StateDispatching
	case "BUILDING":
		// The worker started the job; updated_at is the build start.
		row.State = storage.StateBuilding
	case "REQUEUED":
		// The dispatcher put the job back into its queue after losing the
		// worker (OBS reschedules on worker loss); it is not a build failure.
		row.State = storage.StateScheduled
		row.Details = "requeued: " + m.Reason
	case "SUCCEEDED":
		fu = h.succeeded(ctx, row, m, p)
	case v1.PhaseGenBuildReqs:
		h.genBuildReqs(ctx, row, m, p, pkg, flavor)
	case "ABORTED":
		// A cancelled or killed job is not a build failure (OBS puts the
		// package back to scheduled and builds it again). Superseded and
		// withdrawn jobs never get here: their row carries another job ID or
		// no longer is in flight.
		row.State = storage.StateScheduled
		row.Details = "requeued: aborted"
		if m.Reason != "" {
			row.Details = "requeued: aborted: " + m.Reason
		}
	default:
		row.State = storage.StateFailed
		row.Details = failureDetails(m)
	}
	return row, fu
}

// genBuildReqs stores the build requires the recipe generated and leaves the
// unit for the checker to schedule again (BSSched::BuildJob::set_genbuildreqs:
// the package is no longer blocking, the job is gone). The next job carries the
// requires as build dependencies. Invalid requires, or none to store them
// for, fail the job like in bs_worker.
func (h *Handler) genBuildReqs(ctx context.Context, row *storage.PackageBuildState, m *Message, p buildrepo.Prpa, pkg, flavor string) {
	fail := func(err error) {
		row.State, row.Details = storage.StateFailed, "generated build requires: "+err.Error()
	}
	if m.SourceCommit == "" {
		fail(errors.New("the result names no source commit"))
		return
	}
	if err := v1.ValidateGenBuildReqs(m.GenBuildReqs); err != nil {
		fail(err)
		return
	}
	g := &storage.GenBuildReqs{
		Project: p.Project, Repo: p.Repo, Arch: p.Arch, Package: pkg, Flavor: flavor,
		SourceCommit: m.SourceCommit, Digest: v1.GenBuildReqsDigest(m.GenBuildReqs),
		Requires: v1.ParseGenBuildReqs(m.GenBuildReqs),
	}
	if err := h.Store.SetGenBuildReqs(ctx, g); err != nil {
		fail(fmt.Errorf("storing them failed: %w", err))
		return
	}
	row.State, row.Details = storage.StateBlocked, storage.DetailsGenBuildReqs
}

func rowOf(p buildrepo.Prpa, pkg, flavor, jobID string) *storage.PackageBuildState {
	return &storage.PackageBuildState{
		Project: p.Project, Repo: p.Repo, Arch: p.Arch, Package: pkg, Flavor: flavor, JobID: jobID,
	}
}

// succeeded integrates the binaries at once, or leaves the row in state
// signing when the project signs its RPMs. A result with rsasign archives that
// may be repackaged goes to signing in rsasign mode; the follow-up it asks for
// is returned.
func (h *Handler) succeeded(ctx context.Context, row *storage.PackageBuildState, m *Message, p buildrepo.Prpa) *signing.Followup {
	note := ""
	if h.followupsOn() && signing.HasRSASign(m.Artifacts) {
		fu, why, fail := h.planFollowup(ctx, m, p)
		switch {
		case fail != "":
			row.State, row.Details = storage.StateFailed, fail
			return nil
		case fu != nil:
			row.State = storage.StateSigning
			return fu
		}
		note = why
	}
	h.succeededAsBuilt(ctx, row, m, p)
	if note != "" && row.State != storage.StateFailed {
		row.Details = note // D7: integrated without the repackaging
	}
	return nil
}

// planFollowup decides what a result with rsasign archives comes to: the
// follow-up to ask for, or the reason the unit is integrated as built (plan 07
// D7), or a failure.
func (h *Handler) planFollowup(ctx context.Context, m *Message, p buildrepo.Prpa) (fu *signing.Followup, why, fail string) {
	if m.FollowupStep >= signing.MaxFollowups {
		return nil, "", "maximum followup steps reached"
	}
	file, ok := signing.FollowupFile(m.Artifacts)
	switch {
	case !ok:
		return nil, "rsasign: no follow-up recipe in the results of " + m.Package, ""
	case !strings.HasSuffix(file, ".spec"):
		return nil, "rsasign: follow-up recipe " + file + " is not a spec file", ""
	case !h.Allow.Allowed(p.Project, m.Package):
		return nil, "rsasign: not allowed for " + m.Package, ""
	}
	on, err := h.Signing.Enabled(ctx, p.Project)
	if err != nil {
		return nil, "", "signing failed: " + err.Error()
	}
	if !on {
		return nil, "rsasign: " + p.Project + " has no signing key", ""
	}
	return &signing.Followup{File: file, Step: m.FollowupStep + 1}, "", ""
}

// succeededAsBuilt is the path of every result without a follow-up.
func (h *Handler) succeededAsBuilt(ctx context.Context, row *storage.PackageBuildState, m *Message, p buildrepo.Prpa) {
	if h.Signing != nil && signing.HasRPMs(m.Artifacts) {
		on, err := h.Signing.Enabled(ctx, p.Project)
		if err != nil {
			row.State, row.Details = storage.StateFailed, "signing failed: "+err.Error()
			return
		}
		if on {
			row.State = storage.StateSigning
			return
		}
	}
	j := signing.Job{Package: m.Package, Meta: m.Meta, SourceCommit: m.SourceCommit, Artifacts: m.Artifacts}
	h.integrate(ctx, row, p, j)
}

// integrate puts the binaries of j into the build repository and sets the
// final state of row.
func (h *Handler) integrate(ctx context.Context, row *storage.PackageBuildState, p buildrepo.Prpa, j signing.Job) {
	row.State, row.Meta, row.SourceCommit = storage.StateSucceeded, j.Meta, j.SourceCommit
	fin := indexer.Finished{Prpa: p, Unit: j.Package, Artifacts: j.Artifacts}
	if _, err := h.Integrator.Integrate(ctx, fin); err != nil {
		row.State, row.Meta, row.SourceCommit = storage.StateFailed, "", ""
		row.Details = "indexing failed: " + err.Error()
	}
}

// requestSigning sends the built job to the signer. When that fails the job
// cannot be signed and fails.
func (h *Handler) requestSigning(ctx context.Context, m *Message, p buildrepo.Prpa, pkg, flavor string, fu *signing.Followup) error {
	j := signing.Job{
		JobID: m.JobID, Project: p.Project, Package: m.Package, Target: p.Repo, Architecture: p.Arch,
		Meta: m.Meta, SourceCommit: m.SourceCommit, Artifacts: m.Artifacts,
	}
	if fu != nil {
		j.Mode, j.Followup = signing.ModeRSASign, fu
	}
	err := h.Signing.Request(ctx, j)
	if err == nil {
		return nil
	}
	row := rowOf(p, pkg, flavor, m.JobID)
	row.State, row.Details = storage.StateFailed, "signing failed: "+err.Error()
	if uerr := h.Store.UpsertBuildState(ctx, row); uerr != nil {
		return fmt.Errorf("store build state of %s/%s: %w", p, m.Package, uerr)
	}
	return h.Dirty.JobFinished(ctx, p)
}

// HandleSigned processes one job-signed message: the signer's answer moves a
// job in state signing to finished, integrates the signed binaries and then
// marks the job succeeded, or fails the job when signing failed. Answers for
// superseded jobs and for jobs that are already done are ignored, so a
// redelivered message does no harm.
func (h *Handler) HandleSigned(ctx context.Context, data []byte) error {
	j, err := signing.Decode(data)
	if err != nil {
		return err
	}
	p := buildrepo.Prpa{Project: j.Project, Repo: j.Target, Arch: j.Architecture}
	pkg, flavor := buildrepo.SplitUnit(j.Package)
	cur, err := h.Store.GetBuildState(ctx, p.Project, p.Repo, p.Arch, pkg, flavor)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read build state of %s/%s: %w", p, j.Package, err)
	}
	if cur.JobID != j.JobID || (cur.State != storage.StateSigning && cur.State != storage.StateFinished) {
		return nil
	}
	if j.Followup != nil && j.Error == "" {
		return h.startFollowup(ctx, p, pkg, flavor, j)
	}
	row, err := h.finish(ctx, p, pkg, flavor, j)
	if err != nil {
		return err
	}
	if err := h.Store.UpsertBuildState(ctx, row); err != nil {
		return fmt.Errorf("store build state of %s/%s: %w", p, j.Package, err)
	}
	return h.Dirty.JobFinished(ctx, p)
}

// finish returns the final row of a signed job: failed when signing failed,
// otherwise the result of the integration after the intermediate finished
// state was stored.
func (h *Handler) finish(ctx context.Context, p buildrepo.Prpa, pkg, flavor string, j signing.Job) (*storage.PackageBuildState, error) {
	row := rowOf(p, pkg, flavor, j.JobID)
	if j.Error != "" {
		row.State, row.Details = storage.StateFailed, "signing failed: "+j.Error
		return row, nil
	}
	row.State = storage.StateFinished
	if err := h.Store.UpsertBuildState(ctx, row); err != nil {
		return nil, fmt.Errorf("store finished state of %s/%s: %w", p, j.Package, err)
	}
	final := rowOf(p, pkg, flavor, j.JobID)
	h.integrate(ctx, final, p, j)
	return final, nil
}

func failureDetails(m *Message) string {
	if m.Reason != "" {
		return m.Reason
	}
	if m.ExitCode != nil {
		return fmt.Sprintf("exit code %d", *m.ExitCode)
	}
	return ""
}

// startFollowup handles the answer of the signing stage in rsasign mode: the
// unit goes back to scheduled and the same job is sent out again with the
// follow-up recipe (OBS: the job is re-queued with followupfile set, no
// finished event). The unit lock is held so that the dispatcher's and the
// worker's first messages of the follow-up find the row already scheduled,
// and the job is handed to the dispatcher before the row says scheduled, so
// that a checker pass cannot emit the first phase again in between. The
// answer is dropped when the unit moved on while the stage was signing.
func (h *Handler) startFollowup(ctx context.Context, p buildrepo.Prpa, pkg, flavor string, j signing.Job) error {
	defer h.locks.lock(p.Project + "/" + p.Repo + "/" + p.Arch + "/" + j.Package)()
	cur, err := h.Store.GetBuildState(ctx, p.Project, p.Repo, p.Arch, pkg, flavor)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read build state of %s/%s: %w", p, j.Package, err)
	}
	if cur.JobID != j.JobID || cur.State != storage.StateSigning {
		return nil // superseded, or already answered
	}
	row := rowOf(p, pkg, flavor, j.JobID)
	fu := j.Followup
	switch {
	case !h.followupsOn():
		row.State, row.Details = storage.StateFailed, "followup: not enabled on this server"
	case fu.Step > signing.MaxFollowups:
		row.State, row.Details = storage.StateFailed, "maximum followup steps reached"
	default:
		if err := h.Followups.Enqueue(ctx, j); err != nil {
			row.State, row.Details = storage.StateFailed, "followup failed: "+err.Error()
		} else {
			row.State = storage.StateScheduled
			row.Details = fmt.Sprintf("followup %d/%d: %s", fu.Step, signing.MaxFollowups, fu.File)
		}
	}
	if err := h.Store.UpsertBuildState(ctx, row); err != nil {
		return fmt.Errorf("store build state of %s/%s: %w", p, j.Package, err)
	}
	if row.State == storage.StateFailed {
		return h.Dirty.JobFinished(ctx, p)
	}
	return nil
}
