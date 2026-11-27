package dispatcher

import (
	"context"
	"strings"
	"testing"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

func lostHeartbeat(active ...string) v1.WorkerHeartbeat {
	return v1.WorkerHeartbeat{
		WorkerID: "w1", Status: "IDLE", Architecture: "x86_64", ActiveJobIDs: active,
		Hardware: v1.WorkerHardware{TotalVCPUs: 8, AvailableVCPUs: 4, TotalMemoryMB: 16384, AvailableMemoryMB: 8192},
	}
}

func TestReapLostDispatch(t *testing.T) {
	tests := []struct {
		name         string
		heartbeatAt  time.Duration // after dispatch
		heartbeat    []string      // jobs the heartbeat lists
		reportedRun  bool          // a status reported j1 running
		reapAt       time.Duration // after dispatch
		wantReaps    int
		wantReaped2x int // reaps of a second pass right after
	}{
		{"unlisted after timeout is reaped once", 3 * time.Minute, []string{"other"}, false, 3 * time.Minute, 1, 0},
		{"before timeout is kept", time.Minute, []string{"other"}, false, time.Minute, 0, 0},
		{"acknowledged job is kept", 3 * time.Minute, []string{"other", "j1"}, false, 3 * time.Minute, 0, 0},
		{"job reported running is kept", 3 * time.Minute, []string{"other"}, true, 3 * time.Minute, 0, 0},
		{"only a heartbeat predating the job is no evidence", 5 * time.Second, []string{"other"}, false, 3 * time.Minute, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := newFakeClock()
			d := NewDispatcher(NewMockPublisher(nil), time.Hour)
			d.Registry().SetClock(clock.now)
			d.Registry().UpdateHeartbeat(lostHeartbeat("other"))
			d.EnqueueJob(&v1.BuildJob{
				JobID: "j1", Project: "p", Package: "j1", Target: "t", Architecture: "x86_64",
				Resources: v1.ResourceRequirements{VCPUs: 1, MemoryMB: 1024},
			})
			if w, j, err := d.DispatchNext(context.Background()); err != nil || j == nil || w != "w1" {
				t.Fatalf("dispatch: %s %v %v", w, j, err)
			}
			clock.advance(tt.heartbeatAt)
			d.Registry().UpdateHeartbeat(lostHeartbeat(tt.heartbeat...))
			if tt.reportedRun {
				d.ObserveActiveJobs("w1", []string{"j1"})
			}
			clock.advance(tt.reapAt - tt.heartbeatAt)

			got := d.ReapStaleJobs(clock.now())
			if len(got) != tt.wantReaps {
				t.Fatalf("reaped %d jobs, want %d: %v", len(got), tt.wantReaps, got)
			}
			if tt.wantReaps == 1 {
				if !strings.Contains(got[0].Reason, "never acknowledged") || got[0].WorkerID != "w1" || d.queue.Len() != 1 {
					t.Errorf("reaped %+v, queue length %d", got[0], d.queue.Len())
				}
			}
			if again := d.ReapStaleJobs(clock.now()); len(again) != tt.wantReaped2x {
				t.Errorf("second pass reaped %d jobs, want %d", len(again), tt.wantReaped2x)
			}
		})
	}
}
