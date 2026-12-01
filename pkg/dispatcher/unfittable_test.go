package dispatcher

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

// captureStdout returns what f writes to stdout (the dispatcher logs there).
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	f()
	os.Stdout = old
	_ = w.Close()
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

func TestUnfittableJobIsLoggedOncePerJob(t *testing.T) {
	tests := []struct {
		name    string
		memMB   int64
		vcpus   int32 // 0 keeps the job's default request
		workers []v1.WorkerHeartbeat
		want    int
	}{
		{"larger than every worker", 64 * 1024, 0, []v1.WorkerHeartbeat{busyWorker("w1", 8, 8, false)}, 1},
		{"fits an idle worker", 16 * 1024, 0, []v1.WorkerHeartbeat{busyWorker("w1", 8, 8, false)}, 0},
		{"no worker at all is not a sizing problem", 64 * 1024, 0, nil, 0},
		{"jobs constraint above every worker's vCPUs", 4 * 1024, 64, []v1.WorkerHeartbeat{busyWorker("w1", 8, 8, false)}, 1},
		{"jobs constraint within a worker's vCPUs", 4 * 1024, 8, []v1.WorkerHeartbeat{busyWorker("w1", 8, 8, false)}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newReservationDispatcher(newFakeClock(), 0, tc.workers...)
			job := resJob("big", 2, 1)
			job.Resources.MemoryMB = tc.memMB
			if tc.vcpus > 0 {
				job.Resources.VCPUs = tc.vcpus
			}
			d.EnqueueJob(job)
			out := captureStdout(t, func() {
				for range 3 {
					if _, _, err := d.DispatchNext(context.Background()); err != nil {
						t.Error(err)
					}
				}
			})
			if got := strings.Count(out, "cannot be scheduled"); got != tc.want {
				t.Errorf("log lines = %d, want %d\n%s", got, tc.want, out)
			}
			if tc.want > 0 && tc.vcpus == 0 && !strings.Contains(out, "65536 MB") {
				t.Errorf("log does not name the request: %s", out)
			}
			if tc.want > 0 && d.Queue().Len() != 1 {
				t.Errorf("job must stay queued")
			}
		})
	}
}
