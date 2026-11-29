package worker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

// genBuildReqsPath is where obs-build leaves the build requires a recipe
// generated (%generate_buildrequires), relative to the build root.
const genBuildReqsPath = ".build.packages/OTHER/_generated_buildreqs"

// genBuildReqsResult ports the check bs_worker makes after a build: when
// obs-build left a _generated_buildreqs file that differs from the one the
// job was made with (BuildInfo.GenBuildReqs), the run is no build but a
// genbuildreqs result carrying the file, whatever the exit code of the build
// was. A file that is too big or not printable ASCII fails the job. It
// returns nil when there is nothing to report and the run is judged by its
// exit code. aborted runs are not looked at.
func genBuildReqsResult(buildRoot string, job *v1.BuildJob, commit string, w io.Writer) (*ExecutionResult, error) {
	if job.BuildInfo == nil {
		return nil, nil
	}
	path := filepath.Join(buildRoot, genBuildReqsPath)
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return &ExecutionResult{ExitCode: 1, SourceCommit: commit}, fmt.Errorf("reading generated build requires: %w", err)
	}
	if fi.Size() > v1.MaxGenBuildReqsSize {
		return &ExecutionResult{ExitCode: 1, SourceCommit: commit},
			fmt.Errorf("generated build requires are %d bytes, the limit is %d", fi.Size(), v1.MaxGenBuildReqsSize)
	}
	data, err := os.ReadFile(path) // #nosec G304 -- fixed name below the job's build root
	if err != nil {
		return &ExecutionResult{ExitCode: 1, SourceCommit: commit}, fmt.Errorf("reading generated build requires: %w", err)
	}
	content := string(data)
	if err := v1.ValidateGenBuildReqs(content); err != nil {
		return &ExecutionResult{ExitCode: 1, SourceCommit: commit}, err
	}
	if v1.GenBuildReqsDigest(content) == job.BuildInfo.GenBuildReqs {
		return nil, nil
	}
	fmt.Fprintf(w, "[%s] bsgo-worker: build has different generated build requires\n", time.Now().Format("15:04:05"))
	return &ExecutionResult{
		GenBuildReqsChanged: true, GenBuildReqs: content,
		SourceCommit: commit, Meta: job.BuildInfo.Meta, Release: job.BuildInfo.Release,
	}, nil
}
