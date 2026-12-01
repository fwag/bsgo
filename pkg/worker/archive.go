package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

const (
	// archiveUploadTimeout bounds the upload of the job record.
	archiveUploadTimeout = 2 * time.Minute
	// jobRecordLogName and jobRecordJobName are the names below
	// jobs/<job-id>/ of the build log and the BuildJob a job ran with.
	jobRecordLogName = "build.log"
	jobRecordJobName = "_buildjob.json"
)

// JobRecordKey is the object key of a file of the record of a job. The
// record holds what `bsgo package buildlog` and `bsgo package buildinfo`
// read, and the log server replays; it exists for every finished job, failed
// ones included.
func JobRecordKey(jobID, name string) string {
	return fmt.Sprintf("jobs/%s/%s", jobID, name)
}

// archiveJobRecord uploads the build log and the BuildJob of the job to
// jobs/<job-id>/ in the object store. It is best effort: a failure is
// reported on stderr and never changes the result of the job. The log
// server treats an archived log as the sign that the job is finished, so the
// log goes last.
func (s *ProcessSandbox) archiveJobRecord(ctx context.Context, job *v1.BuildJob, jobDir string) {
	if s.S3Storage == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), archiveUploadTimeout)
	defer cancel()

	data, err := json.Marshal(job)
	if err == nil {
		jobFile := filepath.Join(jobDir, jobRecordJobName)
		if err = os.WriteFile(jobFile, data, 0o600); err == nil {
			err = s.S3Storage.UploadFile(ctx, jobFile, JobRecordKey(job.JobID, jobRecordJobName))
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bsgo-worker: archiving the job of %s: %v\n", job.JobID, err)
	}
	logFile := filepath.Join(jobDir, jobRecordLogName)
	if err := s.S3Storage.UploadFile(ctx, logFile, JobRecordKey(job.JobID, jobRecordLogName)); err != nil {
		fmt.Fprintf(os.Stderr, "bsgo-worker: archiving the log of %s: %v\n", job.JobID, err)
	}
}
