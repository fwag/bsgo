package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	v1 "github.com/openSUSE/bsgo/pkg/proto/v1"
)

// Plan 07 (pesign / rsasign repackaging), worker side. A recipe that uses
// pesign-obs-integration leaves a *.cpio.rsasign archive next to its RPMs in
// the OTHER directory of the build root. The worker uploads everything the
// build left, below a staging prefix, so that the signing stage can sign the
// archive and a second run of the same job (the follow-up) can repackage the
// RPMs with the signatures.

const (
	// projectCertName is the file OBS gives the project certificate in the
	// source directory (signing.ProjectCert).
	projectCertName = "_projectcert.crt"
	// buildJobName is the object holding the BuildJob of the first phase, so
	// that the follow-up is the same job with other sources.
	buildJobName = "_buildjob.json"
	// stagingDirPrefix starts the name of the staging directory below the
	// unit prefix: <unit prefix>followup-<job id>/.
	stagingDirPrefix = "followup-"
	rsasignSuffix    = ".cpio.rsasign"
	// otherDir is where obs-build leaves the results that are no RPMs.
	otherDir = ".build.packages/OTHER"
)

// reservedResultNames are the files the worker writes itself into the result
// directory; a build must not be able to replace them by leaving a file of the
// same name in OTHER, and they are never sources of a follow-up.
var reservedResultNames = map[string]bool{
	"bininfo.json":          true,
	"_slsa_provenance.json": true,
	"build.log":             true,
	"_statistics":           true,
	buildJobName:            true,
	projectCertName:         true,
	"_generated_buildreqs":  true,
}

// needsSSLCertRe matches the recipe markers of bs_worker: "# needssslcertforbuild"
// and, for recipes that cannot hold a comment, "Obs: needssslcertforbuild".
var needsSSLCertRe = regexp.MustCompile(`(?m)^(?:#[ \t]*|Obs:[ \t]*)needssslcertforbuild[ \t\r]*$`)

// maxRecipeScan bounds how much of a recipe is looked at.
const maxRecipeScan = 16 << 20

// recipeNeedsSSLCert reports whether the recipe asks for the project
// certificate (bs_worker: $needssslcert).
func recipeNeedsSSLCert(recipePath string) bool {
	f, err := os.Open(filepath.Clean(recipePath))
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRecipeScan))
	if err != nil {
		return false
	}
	return needsSSLCertRe.Match(data)
}

// writeProjectCert writes the project certificate into the source directory
// when the recipe asks for it and the job carries one.
func writeProjectCert(sourcesDir, recipePath string, bi *v1.BuildInfo, w io.Writer) error {
	if bi == nil || bi.SSLCert == "" || !recipeNeedsSSLCert(recipePath) {
		return nil
	}
	if err := os.WriteFile(filepath.Join(sourcesDir, projectCertName), []byte(bi.SSLCert), 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", projectCertName, err)
	}
	fmt.Fprintf(w, "[%s] bsgo-worker: wrote %s for the recipe (needssslcertforbuild)\n",
		time.Now().Format("15:04:05"), projectCertName)
	return nil
}

// collectsOther reports whether a first-phase build keeps all files of OTHER
// and the RPMs it finds there. It is on exactly for jobs that carry the
// project certificate, which the server sets only when follow-up builds are
// enabled (bsgo-server --sign-followup), so that without the flag the results
// are the ones of earlier versions.
func collectsOther(job *v1.BuildJob) bool {
	return job.Followup == nil && job.BuildInfo != nil && job.BuildInfo.SSLCert != ""
}

// resultPrefix is the object key prefix of the results: the unit prefix, or
// the staging directory below it when the results are the first phase of a
// follow-up.
func resultPrefix(job *v1.BuildJob, target, arch string, others []v1.ChrootRPM) string {
	prefix := artifactPrefix(job, target, arch)
	if hasRSASign(others) {
		return prefix + stagingDirPrefix + job.JobID + "/"
	}
	return prefix
}

func hasRSASign(files []v1.ChrootRPM) bool {
	for _, f := range files {
		if strings.HasSuffix(f.Filename, rsasignSuffix) {
			return true
		}
	}
	return false
}

// stageOtherFiles puts every regular file of OTHER that the worker does not
// write itself and that is no RPM into pkgDir and describes it. The files can
// be as big as the 1.6 GB archive of a kernel: they are linked (or copied) and
// hashed as streams, never read into memory.
func stageOtherFiles(job *v1.BuildJob, buildRoot, pkgDir string, w io.Writer) ([]v1.ChrootRPM, error) {
	if !collectsOther(job) {
		return nil, nil
	}
	dir := filepath.Join(buildRoot, otherDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", otherDir, err)
	}
	var out []v1.ChrootRPM
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || reservedResultNames[name] || strings.HasSuffix(name, ".rpm") {
			continue
		}
		art, err := stageStreamed(filepath.Join(dir, name), filepath.Join(pkgDir, name))
		if err != nil {
			return nil, fmt.Errorf("staging %s: %w", name, err)
		}
		fmt.Fprintf(w, "[%s] bsgo-worker: built artifact: %s (%d bytes, sha256: %s)\n",
			time.Now().Format("15:04:05"), name, art.SizeBytes, art.SHA256[:12])
		out = append(out, art)
	}
	return out, nil
}

// stageStreamed makes dst a hard link of src (a copy when linking is not
// possible) and returns its digest, computed as a stream.
func stageStreamed(src, dst string) (v1.ChrootRPM, error) {
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return v1.ChrootRPM{}, err
	}
	if err := os.Link(src, dst); err != nil {
		if err := copyFileContents(src, dst); err != nil {
			return v1.ChrootRPM{}, err
		}
	}
	f, err := os.Open(filepath.Clean(dst))
	if err != nil {
		return v1.ChrootRPM{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return v1.ChrootRPM{}, err
	}
	return v1.ChrootRPM{Filename: filepath.Base(dst), SHA256: hex.EncodeToString(h.Sum(nil)), SizeBytes: n}, nil
}

// stageBuildJob writes the BuildJob of the first phase into pkgDir. The
// follow-up is this job again, with Followup set (plan 07, D5).
func stageBuildJob(job *v1.BuildJob, pkgDir string) (v1.ChrootRPM, error) {
	data, err := json.Marshal(job)
	if err != nil {
		return v1.ChrootRPM{}, fmt.Errorf("encoding the job: %w", err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, buildJobName), data, 0o600); err != nil {
		return v1.ChrootRPM{}, err
	}
	return v1.ChrootRPM{Filename: buildJobName, SHA256: v1.ComputeSHA256(data), SizeBytes: int64(len(data))}, nil
}

// provenanceFor returns the SLSA statement of the results of a job.
func (s *ProcessSandbox) provenanceFor(_ context.Context, job *v1.BuildJob, artifacts []v1.ChrootRPM, start time.Time) (*v1.InTotoStatement, error) {
	return v1.GenerateSLSAProvenance(job, artifacts, "bsgo-worker", start, time.Now()), nil
}
