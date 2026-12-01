package jobstatus

import (
	"encoding/json"
	"testing"
)

func TestMessageFollowupStep(t *testing.T) {
	tests := []struct {
		name, json string
		want       int
	}{
		{"first phase has no step", `{"job_id":"j","phase":"SUCCEEDED"}`, 0},
		{"follow-up reports its step", `{"job_id":"j","phase":"SUCCEEDED","followup_step":2}`, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m Message
			if err := json.Unmarshal([]byte(tt.json), &m); err != nil {
				t.Fatal(err)
			}
			if m.FollowupStep != tt.want {
				t.Fatalf("FollowupStep = %d, want %d", m.FollowupStep, tt.want)
			}
		})
	}
}
