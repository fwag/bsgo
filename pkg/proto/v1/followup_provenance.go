package v1

import "time"

// FollowupProvenance derives the statement of a follow-up build from the
// statement of the first phase of the same job (OBS reuses it, bs_worker
// followup_slsa_provenance): the subjects become the results of the follow-up,
// the follow-up recipe and step are recorded as internalParameters.followup and
// its inputs, which the first phase produced, are listed as resolved
// dependencies. The first phase's builder, source, build dependencies and start
// time are kept.
func FollowupProvenance(first *InTotoStatement, job *BuildJob, artifacts []ChrootRPM, finishedOn time.Time) *InTotoStatement {
	st := *first
	st.Subject = subjectsOf(artifacts)
	def := st.Predicate.BuildDefinition
	params := make(map[string]any, len(def.InternalParameters)+1)
	for k, v := range def.InternalParameters {
		params[k] = v
	}
	deps := append([]ResolvedDependency(nil), def.ResolvedDependencies...)
	if fu := job.Followup; fu != nil {
		params["followup"] = map[string]any{"file": fu.File, "step": fu.Step}
		for _, in := range fu.Inputs {
			deps = append(deps, ResolvedDependency{
				Name:   in.Filename,
				URI:    "s3://" + in.S3Key,
				Digest: map[string]string{"sha256": in.SHA256},
			})
		}
	}
	def.InternalParameters = params
	def.ResolvedDependencies = deps
	st.Predicate.BuildDefinition = def
	st.Predicate.RunDetails.Metadata.FinishedOn = finishedOn.UTC().Format(time.RFC3339)
	return &st
}
