package dispatcher

import (
	"context"
	"fmt"
	"testing"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

const (
	bfTotalVCPUs = 8
	bfTotalMemMB = 31744
	bfBigVCPUs   = 6
	bfBigMemMB   = 20480
)

func bfJob(id string, vcpus int32, memMB int64) *v1.BuildJob {
	return &v1.BuildJob{
		JobID: id, Project: "p", Package: id, Target: "t", Architecture: "x86_64",
		Resources: v1.ResourceRequirements{VCPUs: vcpus, MemoryMB: memMB},
	}
}

// bfHeartbeat is the worker with the given running jobs and free capacity.
func bfHeartbeat(freeVCPUs int32, freeMemMB int64, active ...string) v1.WorkerHeartbeat {
	return v1.WorkerHeartbeat{
		WorkerID: "w1", Status: "IDLE", Architecture: "x86_64", ActiveJobIDs: active,
		Hardware: v1.WorkerHardware{
			TotalVCPUs: bfTotalVCPUs, AvailableVCPUs: freeVCPUs,
			TotalMemoryMB: bfTotalMemMB, AvailableMemoryMB: freeMemMB,
		},
		TimestampUnix: time.Now().Unix(),
	}
}

// bfDispatcher is a dispatcher with one worker that runs the given job (when
// running is not nil, allocated and acknowledged) and is held for reserved.
func bfDispatcher(running, reserved *v1.BuildJob) *Dispatcher {
	d := NewDispatcher(NewMockPublisher(nil), time.Hour)
	d.SetReserveAfter(time.Hour)
	reg := d.Registry()
	reg.UpdateHeartbeat(bfHeartbeat(bfTotalVCPUs, bfTotalMemMB))
	if running != nil {
		reg.AllocateJobResources("w1", running)
		v, m := running.Resources.Effective()
		reg.UpdateHeartbeat(bfHeartbeat(bfTotalVCPUs-v, bfTotalMemMB-m, running.JobID))
	}
	d.EnqueueJob(reserved)
	d.reservations["w1"] = reserved.JobID
	return d
}

// dispatchedCount enqueues n copies of the candidate and counts how many
// DispatchNext places on the worker.
func dispatchedCount(d *Dispatcher, candidate *v1.BuildJob, n int) int {
	for i := 0; i < n; i++ {
		c := *candidate
		c.JobID = fmt.Sprintf("%s-%d", candidate.JobID, i)
		c.Package = c.JobID
		d.EnqueueJob(&c)
	}
	count := 0
	for i := 0; i < n; i++ {
		_, job, _ := d.DispatchNext(context.Background())
		if job == nil {
			break
		}
		if job.JobID == "reserved" {
			continue
		}
		count++
	}
	return count
}

func TestReservedWorkerBackfill(t *testing.T) {
	big := func(id string) *v1.BuildJob { return bfJob(id, bfBigVCPUs, bfBigMemMB) }
	tests := []struct {
		name      string
		running   *v1.BuildJob
		reserved  *v1.BuildJob
		candidate *v1.BuildJob
		want      int
	}{
		{"small jobs fill what the reserved job leaves", big("running"), big("reserved"), bfJob("s", 1, 2048), 2},
		{"default sized jobs backfill the same", big("running"), big("reserved"), bfJob("s", 0, 0), 2},
		{"memory limit honoured", nil, bfJob("reserved", 2, 28000), bfJob("s", 1, 2048), 1},
		{"vCPU limit honoured without a running job", nil, big("reserved"), bfJob("s", 1, 2048), 2},
		{"big job never backfills", nil, big("reserved"), bfJob("b", 5, 1024), 0},
		{"big by memory never backfills", nil, big("reserved"), bfJob("b", 1, 16000), 0},
		{"big job not placed beside a big running job", big("running"), big("reserved"), big("b"), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := bfDispatcher(tt.running, tt.reserved)
			if got := dispatchedCount(d, tt.candidate, 5); got != tt.want {
				t.Errorf("dispatched %d jobs, want %d", got, tt.want)
			}
		})
	}
}

func TestReservedJobDispatchesWhileBackfilledJobsRun(t *testing.T) {
	running := bfJob("running", bfBigVCPUs, bfBigMemMB)
	d := bfDispatcher(running, bfJob("reserved", bfBigVCPUs, bfBigMemMB))
	if got := dispatchedCount(d, bfJob("s", 1, 2048), 3); got != 2 {
		t.Fatalf("backfilled %d jobs, want 2", got)
	}

	// The running big job ends; both small jobs are still listed.
	reg := d.Registry()
	reg.ReleaseJobResources("w1", "running", nil)
	reg.UpdateHeartbeat(bfHeartbeat(bfTotalVCPUs-2, bfTotalMemMB-4096, "s-0", "s-1"))

	w, job, err := d.DispatchNext(context.Background())
	if err != nil || job == nil || job.JobID != "reserved" || w != "w1" {
		t.Fatalf("dispatch: worker %q job %v err %v, want reserved on w1", w, job, err)
	}
	if _, held := d.ReservedWorker("reserved"); held {
		t.Error("reservation kept after dispatch")
	}
}
