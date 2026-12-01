package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

type activeJobContext struct {
	job               *v1.BuildJob
	cancel            context.CancelFunc
	allocatedMemoryMB int64
	allocatedVCPUs    int32
}

type WorkerDaemon struct {
	mu           sync.Mutex
	cfg          WorkerConfig
	nc           *nats.Conn
	sandbox      Sandbox
	status       string
	activeJobID  string
	activeJobs   map[string]*activeJobContext
	stopChan     chan struct{}
	stopOnce     sync.Once
	cachedHashes []string
	// heartbeatFailing is set while publishing the heartbeat fails.
	heartbeatFailing bool
	// hbSeq is the sequence number of the last heartbeat snapshot.
	hbSeq int64
	wg    sync.WaitGroup
}

func NewWorkerDaemon(cfg WorkerConfig, nc *nats.Conn, sandbox Sandbox) *WorkerDaemon {
	if cfg.Hardware.TotalMemoryMB <= 0 || cfg.Hardware.TotalVCPUs <= 0 {
		det, err := DetectHardware("/proc", "/sys/fs/cgroup", cfg.WorkDir)
		if err != nil {
			det = v1.WorkerHardware{TotalVCPUs: 1, TotalMemoryMB: 2048}
		}
		eff := EffectiveHardware(det, cfg.HardwareOverrides)
		if cfg.Hardware.TotalMemoryMB <= 0 {
			cfg.Hardware.TotalMemoryMB = eff.TotalMemoryMB
		}
		if cfg.Hardware.TotalVCPUs <= 0 {
			cfg.Hardware.TotalVCPUs = eff.TotalVCPUs
		}
	}
	if cfg.Hardware.AvailableMemoryMB <= 0 {
		cfg.Hardware.AvailableMemoryMB = cfg.Hardware.TotalMemoryMB
	}
	if cfg.Hardware.AvailableVCPUs <= 0 {
		cfg.Hardware.AvailableVCPUs = cfg.Hardware.TotalVCPUs
	}

	return &WorkerDaemon{
		cfg:          cfg,
		nc:           nc,
		sandbox:      sandbox,
		status:       "IDLE",
		activeJobs:   make(map[string]*activeJobContext),
		stopChan:     make(chan struct{}),
		cachedHashes: make([]string, 0),
		hbSeq:        time.Now().UnixNano(),
	}
}

func (w *WorkerDaemon) Start(ctx context.Context) error {
	if oc, ok := w.sandbox.(interface{ CleanupOrphans(context.Context) error }); ok {
		_ = oc.CleanupOrphans(ctx)
	}

	go w.runHeartbeats(ctx)

	subject := fmt.Sprintf("bsgo.workers.%s.job", w.cfg.WorkerID)
	sub, err := w.nc.Subscribe(subject, func(msg *nats.Msg) {
		var job v1.BuildJob
		if err := json.Unmarshal(msg.Data, &job); err != nil {
			return
		}
		w.wg.Add(1)
		go func() {
			defer w.wg.Done()
			w.processJob(ctx, &job)
		}()
	})
	if err != nil {
		return fmt.Errorf("failed to subscribe to worker job inbox: %w", err)
	}

	fmt.Printf("[%s] [INFO] Worker registered: id=%s arch=%s builds=%s (%d vCPUs, %dGB RAM)\n",
		time.Now().Format("15:04:05"), w.cfg.WorkerID, w.cfg.Architecture, strings.Join(w.cfg.BuildArchs(), ","), w.cfg.Hardware.TotalVCPUs, w.cfg.Hardware.TotalMemoryMB/1024)
	fmt.Printf("[%s] [INFO] Listening for build jobs on: %s\n", time.Now().Format("15:04:05"), subject)
	fmt.Printf("[%s] [INFO] Emitting heartbeats to: bsgo.workers.heartbeat (Status: IDLE)\n", time.Now().Format("15:04:05"))
	fmt.Printf("[%s] [INFO] Ready for jobs. Waiting for server dispatch...\n", time.Now().Format("15:04:05"))

	select {
	case <-ctx.Done():
	case <-w.stopChan:
	}
	_ = sub.Unsubscribe()
	w.wg.Wait()
	return nil
}

func (w *WorkerDaemon) Stop() {
	w.stopOnce.Do(func() {
		close(w.stopChan)
		w.mu.Lock()
		for _, j := range w.activeJobs {
			if j.cancel != nil {
				j.cancel()
			}
		}
		w.mu.Unlock()
	})
}

func (w *WorkerDaemon) Status() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

func (w *WorkerDaemon) ActiveJobs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var res []string
	for id := range w.activeJobs {
		res = append(res, id)
	}
	return res
}

func (w *WorkerDaemon) runHeartbeats(ctx context.Context) {
	w.emitHeartbeat()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-w.stopChan:
			return
		case <-ticker.C:
			w.emitHeartbeat()
		}
	}
}

func (w *WorkerDaemon) emitHeartbeat() {
	w.mu.Lock()
	var activeIDs []string
	for id := range w.activeJobs {
		activeIDs = append(activeIDs, id)
	}
	var activeID string
	if len(activeIDs) > 0 {
		activeID = activeIDs[0]
	}

	w.hbSeq++
	hb := v1.WorkerHeartbeat{
		Seq:             w.hbSeq,
		WorkerID:        w.cfg.WorkerID,
		Architecture:    w.cfg.Architecture,
		Archs:           w.cfg.BuildArchs(),
		Status:          w.status,
		ActiveJobID:     activeID,
		ActiveJobIDs:    activeIDs,
		Hardware:        w.cfg.Hardware,
		CachedRPMHashes: append([]string(nil), w.cachedHashes...),
		ConstrainedOnly: w.cfg.ConstrainedOnly,
		TimestampUnix:   time.Now().Unix(),
	}
	w.mu.Unlock()

	data, err := json.Marshal(hb)
	if err == nil {
		w.publishHeartbeat(data)
		if w.cfg.StateDir != "" {
			_ = os.MkdirAll(w.cfg.StateDir, 0750)
			_ = os.WriteFile(filepath.Join(w.cfg.StateDir, "status.json"), data, 0600)
		}
	}
}

// maxCachedHashes bounds the artifact digests a heartbeat advertises. The
// heartbeat is a single NATS message: left to grow with every build it
// exceeds the server's max_payload (1 MiB by default, about 15000 digests),
// the publish fails and the worker goes silent while it keeps building.
const maxCachedHashes = 4096

// rememberHash records the digest of a built artifact for the heartbeat. The
// list holds each digest once and drops the oldest beyond maxCachedHashes.
// The caller holds w.mu.
func (w *WorkerDaemon) rememberHash(sha string) {
	for i, h := range w.cachedHashes {
		if h == sha {
			w.cachedHashes = append(w.cachedHashes[:i], w.cachedHashes[i+1:]...)
			break
		}
	}
	w.cachedHashes = append(w.cachedHashes, sha)
	if over := len(w.cachedHashes) - maxCachedHashes; over > 0 {
		w.cachedHashes = append(w.cachedHashes[:0], w.cachedHashes[over:]...)
	}
}

// publishHeartbeat sends a heartbeat. A failure is logged when it starts and
// when it ends, not on every 2 second tick.
func (w *WorkerDaemon) publishHeartbeat(data []byte) {
	err := w.nc.Publish("bsgo.workers.heartbeat", data)
	w.mu.Lock()
	failing := w.heartbeatFailing
	w.heartbeatFailing = err != nil
	w.mu.Unlock()
	switch {
	case err != nil && !failing:
		fmt.Printf("[%s] [ERROR] heartbeat publish failed (%d bytes): %v\n", time.Now().Format("15:04:05"), len(data), err)
	case err == nil && failing:
		fmt.Printf("[%s] [INFO] heartbeat publish recovered\n", time.Now().Format("15:04:05"))
	}
}

func (w *WorkerDaemon) processJob(parentCtx context.Context, job *v1.BuildJob) {
	jobCtx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	reqMem, reqVCPUs, outcome := w.allocateJob(job, cancel)
	switch outcome {
	case allocDuplicate:
		fmt.Printf("[%s] [JOB] %s: already running, ignoring the repeated dispatch\n",
			time.Now().Format("15:04:05"), job.JobID)
		return
	case allocNoCapacity:
		fmt.Printf("[%s] [JOB] %s: does not fit the free capacity, refusing it for requeue\n",
			time.Now().Format("15:04:05"), job.JobID)
		w.publishRefusal(job)
		return
	}
	defer w.releaseJob(job.JobID, reqMem, reqVCPUs)

	if ctrlSub := w.subscribeJobAbort(job.JobID, cancel); ctrlSub != nil {
		defer func() { _ = ctrlSub.Unsubscribe() }()
	}

	w.publishStatusUpdate(job, "BUILDING", 0, nil, nil)

	natsLog := &natsLogWriter{nc: w.nc, jobID: job.JobID}
	res, execErr := w.sandbox.Execute(jobCtx, job, natsLog)

	phase, exitCode := determineJobOutcome(jobCtx, execErr, res)
	w.publishStatusUpdate(job, phase, exitCode, res, execErr)

	w.mu.Lock()
	if phase == "SUCCEEDED" && res != nil {
		for _, a := range res.Artifacts {
			w.rememberHash(a.SHA256)
		}
	}
	w.mu.Unlock()

	logJobCompletion(job, phase, exitCode, res)
}

type allocOutcome int

const (
	allocOK allocOutcome = iota
	// allocDuplicate: the worker already runs a job with this ID.
	allocDuplicate
	// allocNoCapacity: the job does not fit the worker's free capacity.
	allocNoCapacity
)

// fitsFree reports whether the granted vCPUs and memory fit what the worker
// has left. A worker that states no total for a resource is not checked for it.
func fitsFree(hw v1.WorkerHardware, vcpus int32, mem int64) bool {
	if hw.TotalVCPUs > 0 && vcpus > hw.AvailableVCPUs {
		return false
	}
	return hw.TotalMemoryMB <= 0 || mem <= hw.AvailableMemoryMB
}

// publishRefusal tells the dispatcher the job was not started for lack of
// capacity; it queues the job again and does not count a failure.
func (w *WorkerDaemon) publishRefusal(job *v1.BuildJob) {
	w.mu.Lock()
	seq := w.hbSeq
	w.mu.Unlock()
	data, _ := json.Marshal(map[string]any{
		"heartbeat_seq": seq,
		"job_id":        job.JobID,
		"project":       job.Project,
		"package":       job.Package,
		"target":        job.Target,
		"architecture":  job.Architecture,
		"worker_id":     w.cfg.WorkerID,
		"phase":         "REQUEUED",
		"reason":        v1.ReasonWorkerCapacity,
	})
	_ = w.nc.Publish("bsgo.status", data)
	w.emitHeartbeat() // its Seq is above heartbeat_seq: the dispatcher may place again
}

// allocateJob reserves the resources of job and registers it as active. It
// changes nothing when the worker already runs a job with this ID (a
// repeated dispatch must neither start a second build in the same job
// directory nor disturb the running one) or when the job does not fit the
// capacity left.
func (w *WorkerDaemon) allocateJob(job *v1.BuildJob, cancel context.CancelFunc) (int64, int32, allocOutcome) {
	w.mu.Lock()
	if _, running := w.activeJobs[job.JobID]; running {
		w.mu.Unlock()
		return 0, 0, allocDuplicate
	}
	reqVCPUs, reqMem := grantResources(job.Resources, w.cfg.Hardware)
	if !fitsFree(w.cfg.Hardware, reqVCPUs, reqMem) {
		w.mu.Unlock()
		return 0, 0, allocNoCapacity
	}
	job.Resources.VCPUs = reqVCPUs
	job.Resources.MemoryMB = reqMem
	w.cfg.Hardware.AvailableMemoryMB -= reqMem
	if w.cfg.Hardware.AvailableMemoryMB < 0 {
		w.cfg.Hardware.AvailableMemoryMB = 0
	}
	w.cfg.Hardware.AvailableVCPUs -= reqVCPUs
	if w.cfg.Hardware.AvailableVCPUs < 0 {
		w.cfg.Hardware.AvailableVCPUs = 0
	}
	w.activeJobID = job.JobID
	w.activeJobs[job.JobID] = &activeJobContext{
		job:               job,
		cancel:            cancel,
		allocatedMemoryMB: reqMem,
		allocatedVCPUs:    reqVCPUs,
	}
	if w.cfg.Hardware.AvailableMemoryMB < 1024 || w.cfg.Hardware.AvailableVCPUs < 1 {
		w.status = "BUSY"
	} else {
		w.status = "IDLE"
	}
	w.mu.Unlock()
	w.emitHeartbeat()

	fmt.Printf("[%s] [JOB] %s: started build for %s/%s (arch: %s)\n",
		time.Now().Format("15:04:05"), job.JobID, job.Project, job.Package, job.Architecture)
	return reqMem, reqVCPUs, allocOK
}

func (w *WorkerDaemon) releaseJob(jobID string, reqMem int64, reqVCPUs int32) {
	w.mu.Lock()
	w.cfg.Hardware.AvailableMemoryMB += reqMem
	if w.cfg.Hardware.AvailableMemoryMB > w.cfg.Hardware.TotalMemoryMB {
		w.cfg.Hardware.AvailableMemoryMB = w.cfg.Hardware.TotalMemoryMB
	}
	w.cfg.Hardware.AvailableVCPUs += reqVCPUs
	if w.cfg.Hardware.AvailableVCPUs > w.cfg.Hardware.TotalVCPUs {
		w.cfg.Hardware.AvailableVCPUs = w.cfg.Hardware.TotalVCPUs
	}
	delete(w.activeJobs, jobID)
	if len(w.activeJobs) == 0 {
		w.activeJobID = ""
		w.status = "IDLE"
	} else {
		for id := range w.activeJobs {
			w.activeJobID = id
			break
		}
		if w.cfg.Hardware.AvailableMemoryMB >= 1024 && w.cfg.Hardware.AvailableVCPUs >= 1 {
			w.status = "IDLE"
		} else {
			w.status = "BUSY"
		}
	}
	w.mu.Unlock()
	w.emitHeartbeat()
}

func (w *WorkerDaemon) subscribeJobAbort(jobID string, cancel context.CancelFunc) *nats.Subscription {
	sub, _ := w.nc.Subscribe(fmt.Sprintf("bsgo.jobs.%s.control", jobID), func(msg *nats.Msg) {
		var ctrl v1.JobControl
		if err := json.Unmarshal(msg.Data, &ctrl); err == nil && ctrl.Action == "ABORT" {
			if ctrl.JobID == jobID {
				cancel()
			}
		}
	})
	if sub != nil {
		_ = w.nc.Flush()
	}
	return sub
}

func logJobCompletion(job *v1.BuildJob, phase string, exitCode int, res *ExecutionResult) {
	if phase == "SUCCEEDED" {
		artCount := 0
		if res != nil {
			artCount = len(res.Artifacts)
		}
		totalSec := 0.0
		if res != nil {
			totalSec = res.TotalSeconds
		}
		fmt.Printf("[%s] [JOB] %s: build SUCCEEDED in %.2fs (%d artifacts)\n",
			time.Now().Format("15:04:05"), job.JobID, totalSec, artCount)
	} else {
		fmt.Printf("[%s] [JOB] %s: build %s (exit code: %d)\n",
			time.Now().Format("15:04:05"), job.JobID, phase, exitCode)
	}
}

func determineJobOutcome(jobCtx context.Context, execErr error, res *ExecutionResult) (string, int) {
	if jobCtx.Err() != nil {
		return "ABORTED", 137
	}
	if res != nil && res.Aborted {
		return "ABORTED", res.ExitCode
	}
	if res != nil && res.GenBuildReqsChanged {
		return v1.PhaseGenBuildReqs, 0
	}
	if execErr != nil || (res != nil && res.ExitCode != 0) {
		if res != nil {
			return "FAILED", res.ExitCode
		}
		return "FAILED", 1
	}
	return "SUCCEEDED", 0
}

func (w *WorkerDaemon) publishStatusUpdate(job *v1.BuildJob, phase string, exitCode int, res *ExecutionResult, execErr error) {
	status := map[string]any{
		"job_id":       job.JobID,
		"project":      job.Project,
		"package":      job.Package,
		"target":       job.Target,
		"architecture": job.Architecture,
		"worker_id":    w.cfg.WorkerID,
		"phase":        phase,
		"exit_code":    exitCode,
	}
	if execErr != nil {
		status["reason"] = execErr.Error()
	} else if phase == "ABORTED" {
		status["reason"] = "aborted by control message or worker shutdown"
	}
	if phase == "SUCCEEDED" && job.Followup != nil {
		status["followup_step"] = job.Followup.Step
	}
	if res != nil {
		status["artifacts"] = res.Artifacts
		status["total_seconds"] = res.TotalSeconds
		addBuildProvenance(status, res)
	}
	data, _ := json.Marshal(status)
	_ = w.nc.Publish("bsgo.status", data)
}

// addBuildProvenance adds the fields downstream consumers (indexer, build
// state store) need: the exact source commit, the meta and the release.
func addBuildProvenance(status map[string]any, res *ExecutionResult) {
	if res.SourceCommit != "" {
		status["source_commit"] = res.SourceCommit
	}
	if res.GenBuildReqsChanged {
		status["genbuildreqs"] = res.GenBuildReqs
	}
	if res.Meta != "" {
		status["meta"] = res.Meta
	}
	if res.Release != "" {
		status["release"] = res.Release
	}
}

type natsLogWriter struct {
	nc    *nats.Conn
	jobID string
}

func (w *natsLogWriter) Write(p []byte) (n int, err error) {
	subject := fmt.Sprintf("bsgo.logs.%s", w.jobID)
	err = w.nc.Publish(subject, p)
	return len(p), err
}

// grantResources returns the vCPUs and memory a job is granted: its request
// (defaults 1 vCPU / 2048 MiB) capped at the worker's effective capacity. The
// sandbox, including obs-build --jobs, sees only the granted values.
func grantResources(req v1.ResourceRequirements, total v1.WorkerHardware) (int32, int64) {
	vcpus, mem := req.Effective()
	return min(vcpus, max(total.TotalVCPUs, 1)), min(mem, total.TotalMemoryMB)
}
