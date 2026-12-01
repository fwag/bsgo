// Package signing is the RPM signing stage between a finished build and the
// integration of its binaries into the build repository (OBS: job state
// "signing", bs_signer:signjob). Workers never see keys: the stage downloads
// the unsigned RPMs, signs them with rpmsign through bsgo-sign-helper (which
// asks bsgo-signd for the signature), verifies them against the project public
// key, re-extracts the binary index and uploads the signed files in place.
package signing

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
)

// Job is the payload of both signing messages. A request (job-finished) lists
// the unsigned artifacts as the worker reported them. The answer (job-signed)
// lists the artifacts after signing, with their new sha256, or carries Error.
type Job struct {
	JobID        string             `json:"job_id"`
	Project      string             `json:"project"`
	Package      string             `json:"package"`
	Target       string             `json:"target"`
	Architecture string             `json:"architecture"`
	Meta         string             `json:"meta,omitempty"`
	SourceCommit string             `json:"source_commit,omitempty"`
	Artifacts    []indexer.Artifact `json:"artifacts"`
	// Mode selects what the stage signs: ModeRPM (the default, empty) signs
	// RPMs and the provenance, ModeRSASign signs the *.cpio.rsasign archives
	// of a pesign-obs-integration build and asks for a follow-up build.
	Mode string `json:"mode,omitempty"`
	// Followup is set in ModeRSASign: the recipe of the follow-up build and
	// the step it is (1 for the first). The answer carries it back unchanged.
	Followup *Followup `json:"followup,omitempty"`
	// Error is set on an answer when signing failed for good.
	Error string `json:"error,omitempty"`
}

// Signing modes.
const (
	ModeRPM      = ""
	ModeRSASign  = "rsasign"
	rsasignExt   = ".cpio.rsasign"
	sigExt       = ".sig"
	ProjectCert  = "_projectcert.crt"
	MaxFollowups = 3 // bs_signer $max_followupsteps
)

// Followup names the follow-up build that integrates the signatures
// (bs_signer: the job's followupfile and followupsteps).
type Followup struct {
	// File is the recipe of the follow-up build, for pesign-obs-integration
	// pesign-repackage.spec.
	File string `json:"file"`
	// Step counts the follow-up builds of the job, from 1.
	Step int `json:"step"`
}

// FollowupFile returns the recipe of the follow-up build for the results of a
// build: when they contain an rsasign archive, the first .spec or .dsc file by
// name (bs_signer signjob, "grep {/\.(spec|dsc)$/} @files"). bsgo only builds
// .spec follow-ups, callers must check the extension.
func FollowupFile(arts []indexer.Artifact) (string, bool) {
	var names []string
	rsasign := false
	for _, a := range arts {
		switch {
		case strings.HasSuffix(a.Filename, ".rsasign"):
			rsasign = true
		case strings.HasSuffix(a.Filename, ".spec"), strings.HasSuffix(a.Filename, ".dsc"):
			names = append(names, a.Filename)
		}
	}
	if !rsasign || len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	return names[0], true
}

// HasRSASign reports whether the results contain an rsasign archive.
func HasRSASign(arts []indexer.Artifact) bool {
	for _, a := range arts {
		if strings.HasSuffix(a.Filename, rsasignExt) {
			return true
		}
	}
	return false
}

// ErrMalformed marks a message that can never be processed; it is dropped,
// not retried.
var ErrMalformed = errors.New("malformed signing message")

// Decode parses a signing message.
func Decode(data []byte) (Job, error) {
	var j Job
	if err := json.Unmarshal(data, &j); err != nil {
		return Job{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	if j.JobID == "" || j.Project == "" || j.Package == "" || j.Target == "" || j.Architecture == "" {
		return Job{}, fmt.Errorf("%w: job %q lacks identity", ErrMalformed, j.JobID)
	}
	switch j.Mode {
	case ModeRPM:
	case ModeRSASign:
		if j.Followup == nil || j.Followup.File == "" || j.Followup.Step < 1 {
			return Job{}, fmt.Errorf("%w: rsasign job %q lacks a follow-up file or step", ErrMalformed, j.JobID)
		}
	default:
		return Job{}, fmt.Errorf("%w: job %q has unknown mode %q", ErrMalformed, j.JobID, j.Mode)
	}
	return j, nil
}

// Encode serializes a signing message.
func Encode(j Job) ([]byte, error) { return json.Marshal(j) }

// HasRPMs reports whether the job produced anything the stage signs.
func HasRPMs(arts []indexer.Artifact) bool {
	for _, a := range arts {
		if isRPM(a.Filename) {
			return true
		}
	}
	return false
}
