package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/openSUSE/bsgo/pkg/dispatcher"
	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
	natsqueue "github.com/openSUSE/bsgo/pkg/queue/nats"
	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
	"github.com/openSUSE/bsgo/pkg/signing"
)

// Follow-up builds (plan 07): the second phase of a signed build is the same
// job published again with Followup set.

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ";") }

func (l *stringList) Set(v string) error {
	*l = append(*l, v)
	return nil
}

var _ flag.Value = (*stringList)(nil)

// rsasignAllowList returns the allow-list of the server: the built-in rules,
// then the rules of BSGO_RSASIGN_ALLOW (separated by ";"), then the rules of
// --rsasign-allow; a later rule replaces an earlier one for the same project
// pattern.
func rsasignAllowList(flagRules []string) (*signing.AllowList, error) {
	var rules []string
	if env := os.Getenv("BSGO_RSASIGN_ALLOW"); env != "" {
		rules = append(rules, env)
	}
	rules = append(rules, flagRules...)
	return signing.ParseAllowList(rules...)
}

// buildJobFile is the object of the first phase holding its BuildJob.
const buildJobFile = "_buildjob.json"

// notFollowupInput are the files of the first phase that a follow-up does not
// receive as sources: the files the worker writes for the server's sake.
var notFollowupInput = map[string]bool{
	"bininfo.json":          true,
	"_slsa_provenance.json": true,
	"build.log":             true,
	"_statistics":           true,
	buildJobFile:            true,
}

// objectReader reads a small object.
type objectReader interface {
	GetObject(ctx context.Context, key string) ([]byte, error)
}

// followupQueue implements jobstatus.Followups.
type followupQueue struct {
	js      streamPublisher
	disp    *dispatcher.Dispatcher
	objects objectReader
}

// Enqueue implements jobstatus.Followups: it rebuilds the job of the first
// phase from _buildjob.json, sets Followup and publishes it (JetStream message
// ID <job id>#followup<step>, so a redelivered answer publishes nothing new)
// and enqueues it in the dispatcher.
func (q *followupQueue) Enqueue(ctx context.Context, j signing.Job) error {
	if j.Followup == nil {
		return errors.New("signing answer has no follow-up")
	}
	key, ok := artifactKey(j.Artifacts, buildJobFile)
	if !ok {
		return fmt.Errorf("the results of job %s lack %s", j.JobID, buildJobFile)
	}
	raw, err := q.objects.GetObject(ctx, key)
	if err != nil {
		return fmt.Errorf("reading %s: %w", key, err)
	}
	var stored v1.BuildJob
	if err := json.Unmarshal(raw, &stored); err != nil {
		return fmt.Errorf("parsing %s: %w", key, err)
	}
	job, err := followupJob(&stored, j)
	if err != nil {
		return err
	}
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("marshal follow-up of job %s: %w", job.JobID, err)
	}
	msgID := followupMsgID(job.JobID, j.Followup.Step)
	if _, err := q.js.Publish(ctx, natsqueue.SubjectJobsPending, data, jetstream.WithMsgID(msgID)); err != nil {
		return fmt.Errorf("publish follow-up of job %s: %w", job.JobID, err)
	}
	q.disp.EnqueueJob(job)
	logf("DISPATCHER", "enqueued follow-up %d of job %s (%s/%s %s, %s)",
		j.Followup.Step, job.JobID, job.Project, job.Package, job.Target+"/"+job.Architecture, j.Followup.File)
	return nil
}

// followupMsgID is the JetStream message ID of a follow-up, distinct from the
// first emission (the job ID) and from every other step.
func followupMsgID(jobID string, step int) string { return fmt.Sprintf("%s#followup%d", jobID, step) }

func artifactKey(arts []indexer.Artifact, name string) (string, bool) {
	for _, a := range arts {
		if a.Filename == name {
			return a.S3Key, true
		}
	}
	return "", false
}

// followupJob turns the stored job of the first phase into its follow-up. The
// inputs are the staged files of the signed answer (RPMs, OTHER files, the
// rsasign archives, their signatures and the certificate); everything must lie
// in the staging directory of the stored job.
func followupJob(stored *v1.BuildJob, j signing.Job) (*v1.BuildJob, error) {
	if stored.JobID != j.JobID || stored.Project != j.Project || stored.Package != j.Package {
		return nil, fmt.Errorf("the stored job %s (%s/%s) is not job %s (%s/%s)",
			stored.JobID, stored.Project, stored.Package, j.JobID, j.Project, j.Package)
	}
	if stored.BuildInfo == nil || stored.Followup != nil {
		return nil, errors.New("the stored job is not a first-phase build job")
	}
	buildJobKey, _ := artifactKey(j.Artifacts, buildJobFile)
	stage := path.Dir(buildJobKey) + "/"
	fu := &v1.Followup{File: j.Followup.File, Step: j.Followup.Step}
	for _, a := range j.Artifacts {
		if path.Dir(a.S3Key)+"/" != stage {
			return nil, fmt.Errorf("%s is stored at %s, outside %s", a.Filename, a.S3Key, stage)
		}
		switch a.Filename {
		case "build.log":
			fu.LogKey = a.S3Key
		case "_slsa_provenance.json":
			fu.ProvenanceKey = a.S3Key
		}
		if notFollowupInput[a.Filename] {
			continue
		}
		fu.Inputs = append(fu.Inputs, v1.FollowupInput{Filename: a.Filename, S3Key: a.S3Key, SHA256: a.SHA256, Size: a.Size})
	}
	sort.Slice(fu.Inputs, func(i, k int) bool { return fu.Inputs[i].Filename < fu.Inputs[k].Filename })
	job := *stored
	job.Followup = fu
	job.CreatedAtUnix = time.Now().Unix()
	return &job, nil
}
