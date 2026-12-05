// Release 1 (H1 decision 8): the exported sequence verdict is the evaluator version recorded in the export
// (DECISION-EVAL-SEQ-5S-1, or v1 when the record names none). The release's sequence evaluator, decision_eval-1, is
// not part of a release-1 export, so the panel must not let the recorded verdict read as the decision_eval outcome.
// Evaluator origin only (the Brain origin never receives a sequence verdict).
export const RELEASE_SEQUENCE_EVALUATOR = 'decision_eval-1'

export function sequenceEvalVersion(version?: string | null): string {
  return version || 'DECISION-EVAL-SEQ-v1'
}

export function SequenceEvalScope({ version }: { version?: string | null }) {
  const v = sequenceEvalVersion(version)
  if (v === RELEASE_SEQUENCE_EVALUATOR) return null
  return (
    <span className="dim" data-testid="factory-sequence-evaluation-scope" data-version={v}>
      Recorded by <code>{v}</code>, an earlier evaluator version. This is not the {RELEASE_SEQUENCE_EVALUATOR} outcome:{' '}
      {RELEASE_SEQUENCE_EVALUATOR} results are not part of this export. Neither is a scientific qualification.
    </span>
  )
}
