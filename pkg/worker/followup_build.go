package worker

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

// maxFollowupSteps is signing.MaxFollowups (bs_signer $max_followupsteps); a
// test keeps the two equal. The worker does not import the signing package.
const maxFollowupSteps = 3

// maxProvenanceSize bounds the first-phase statement the worker reads.
const maxProvenanceSize = 64 << 20

// validName reports whether name is one plain file name.
func validName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name &&
		!strings.ContainsAny(name, "\\\x00")
}

// followupPrefix is the staging prefix of the first phase of job, the only
// place a follow-up may read its inputs from.
func followupPrefix(job *v1.BuildJob) (string, error) {
	target, arch, err := jobTargetArch(job)
	if err != nil {
		return "", err
	}
	return artifactPrefix(job, target, arch) + stagingDirPrefix + job.JobID + "/", nil
}

// validateFollowup checks a follow-up job before anything is downloaded: the
// scheduler fills it in, the worker must not trust it blindly because its
// inputs end up in the source directory of a build.
func validateFollowup(job *v1.BuildJob) error {
	fu := job.Followup
	switch {
	case job.BuildInfo == nil:
		return errors.New("follow-up job has no buildinfo")
	case fu.Step < 1 || fu.Step > maxFollowupSteps:
		return fmt.Errorf("follow-up step %d is outside 1..%d", fu.Step, maxFollowupSteps)
	case !validName(fu.File) || !strings.HasSuffix(fu.File, ".spec"):
		return fmt.Errorf("follow-up recipe %q is not a plain .spec file name", fu.File)
	}
	prefix, err := followupPrefix(job)
	if err != nil {
		return err
	}
	if fu.ProvenanceKey != "" && !strings.HasPrefix(fu.ProvenanceKey, prefix) {
		return fmt.Errorf("provenance key %q is outside %s", fu.ProvenanceKey, prefix)
	}
	seen := map[string]bool{}
	for _, in := range fu.Inputs {
		if err := validateFollowupInput(in, prefix); err != nil {
			return err
		}
		if seen[in.Filename] {
			return fmt.Errorf("follow-up input %s is listed twice", in.Filename)
		}
		seen[in.Filename] = true
	}
	if !seen[fu.File] {
		return fmt.Errorf("follow-up recipe %s is not among the inputs", fu.File)
	}
	return nil
}

func validateFollowupInput(in v1.FollowupInput, prefix string) error {
	switch {
	case !validName(in.Filename):
		return fmt.Errorf("follow-up input name %q is not a plain file name", in.Filename)
	case reservedResultNames[in.Filename] && in.Filename != projectCertName:
		return fmt.Errorf("follow-up input %s is a file of the worker, not a source", in.Filename)
	case !strings.HasPrefix(in.S3Key, prefix):
		return fmt.Errorf("follow-up input %s has key %q outside %s", in.Filename, in.S3Key, prefix)
	case len(in.SHA256) != 64:
		return fmt.Errorf("follow-up input %s has no valid sha256", in.Filename)
	}
	if _, err := hex.DecodeString(in.SHA256); err != nil {
		return fmt.Errorf("follow-up input %s has a non-hex sha256", in.Filename)
	}
	return nil
}

// setupFollowupSources fills the source directory of a follow-up build: the
// project certificate first (bs_worker getsslcert, written for every follow-up),
// then every input, sha256 checked, under the name OBS gives it. The signed
// certificate among the inputs, if any, replaces the one of the job. It
// returns the recipe to build and the source commit of the first phase.
func (s *ProcessSandbox) setupFollowupSources(ctx context.Context, job *v1.BuildJob, sourcesDir string, w io.Writer) (specFile, commit string, err error) {
	if err := validateFollowup(job); err != nil {
		return "", "", err
	}
	if s.S3Storage == nil {
		return "", "", errors.New("follow-up job needs an object store for its inputs")
	}
	if cert := job.BuildInfo.SSLCert; cert != "" {
		if err := os.WriteFile(filepath.Join(sourcesDir, projectCertName), []byte(cert), 0o600); err != nil {
			return "", "", fmt.Errorf("writing %s: %w", projectCertName, err)
		}
	}
	for _, in := range job.Followup.Inputs {
		if err := s.fetchFollowupInput(ctx, in, sourcesDir); err != nil {
			return "", "", fmt.Errorf("follow-up input %s: %w", in.Filename, err)
		}
		fmt.Fprintf(w, "[%s] bsgo-worker: follow-up %d input %s (%d bytes, sha256: %s)\n",
			time.Now().Format("15:04:05"), job.Followup.Step, in.Filename, in.Size, in.SHA256[:12])
	}
	return filepath.Join(sourcesDir, job.Followup.File), job.BuildInfo.SourceCommit, nil
}

func (s *ProcessSandbox) fetchFollowupInput(ctx context.Context, in v1.FollowupInput, sourcesDir string) error {
	rc, _, _, err := s.S3Storage.GetObject(ctx, in.S3Key)
	if err != nil {
		return err
	}
	defer rc.Close()
	return streamVerified(rc, filepath.Join(sourcesDir, in.Filename), in.SHA256, in.Size, 0o600)
}

// provenanceFor returns the SLSA statement of the results of a job. A
// follow-up reuses the statement of the first phase (bs_worker 5136-5138) with
// the subjects of its own results; the first phase is the one that checked out
// the source and resolved the build dependencies, both unchanged.
func (s *ProcessSandbox) provenanceFor(ctx context.Context, job *v1.BuildJob, artifacts []v1.ChrootRPM, start time.Time) (*v1.InTotoStatement, error) {
	if job.Followup == nil || job.Followup.ProvenanceKey == "" {
		st := v1.GenerateSLSAProvenance(job, artifacts, "bsgo-worker", start, time.Now())
		if job.Followup != nil {
			st = v1.FollowupProvenance(st, job, artifacts, time.Now())
		}
		return st, nil
	}
	rc, _, _, err := s.S3Storage.GetObject(ctx, job.Followup.ProvenanceKey)
	if err != nil {
		return nil, fmt.Errorf("reading the provenance of the first phase: %w", err)
	}
	defer rc.Close()
	var first v1.InTotoStatement
	if err := json.NewDecoder(io.LimitReader(rc, maxProvenanceSize)).Decode(&first); err != nil {
		return nil, fmt.Errorf("parsing the provenance of the first phase: %w", err)
	}
	return v1.FollowupProvenance(&first, job, artifacts, time.Now()), nil
}
