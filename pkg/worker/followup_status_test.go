package worker_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	"github.com/openSUSE/bsgo/pkg/worker"
)

// A follow-up reports its step with SUCCEEDED; an ordinary job's status has
// no such field (the wire format is unchanged).
func TestWorkerReportsFollowupStep(t *testing.T) {
	tests := []struct {
		name     string
		followup *v1.Followup
		want     any
	}{
		{"ordinary job", nil, nil},
		{"follow-up step 2", &v1.Followup{File: "pesign-repackage.spec", Step: 2}, float64(2)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			_, url := runEmbeddedNATS(t)
			nc, err := nats.Connect(url)
			if err != nil {
				t.Fatal(err)
			}
			defer nc.Close()
			got := make(chan map[string]any, 4)
			_, _ = nc.Subscribe("bsgo.status", func(msg *nats.Msg) {
				var st map[string]any
				if json.Unmarshal(msg.Data, &st) == nil && st["phase"] == "SUCCEEDED" {
					got <- st
				}
			})
			cfg := worker.WorkerConfig{WorkerID: "w-fu", Architecture: "x86_64", Hardware: v1.WorkerHardware{
				TotalVCPUs: 2, AvailableVCPUs: 2, TotalMemoryMB: 4096, AvailableMemoryMB: 4096,
			}}
			d := worker.NewWorkerDaemon(cfg, nc, &worker.MockSandbox{})
			go func() { _ = d.Start(ctx) }()
			defer d.Stop()
			time.Sleep(100 * time.Millisecond)
			data, _ := json.Marshal(&v1.BuildJob{JobID: "j", Project: "p", Package: "k", Architecture: "x86_64", Followup: tc.followup})
			_ = nc.Publish("bsgo.workers.w-fu.job", data)
			select {
			case st := <-got:
				if st["followup_step"] != tc.want {
					t.Errorf("followup_step = %v, want %v", st["followup_step"], tc.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no SUCCEEDED status")
			}
		})
	}
}
