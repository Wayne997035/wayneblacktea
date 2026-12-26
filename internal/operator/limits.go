// Package operator runs the standing operators: model jobs with a fixed
// manifest that run on a schedule or on request, keep their state in the
// database and cannot spend more than the limits below. [F1224-591]
package operator

import "time"

// Keys of the operators, in display order. [F1224-591]
const (
	KeyActivityReview  = "activity_review"
	KeyActivityDigest  = "activity_digest"
	KeyKnowledgeDigest = "knowledge_digest"
	KeyPlaybookReview  = "playbook_review"
)

// Limits of one run and of one Taipei day. They are set here and nowhere else.
// [F1224-595]
const (
	MaxInputRunes       = 40_000          // characters sent in one model call
	MaxCalls            = 5               // model calls of one run
	MaxRunMicroUSD      = 30_000          // US$0.03 per run
	MaxRunDuration      = 5 * time.Minute // wall clock of one run
	DailyMicroUSD       = 100_000         // US$0.10 per day, all operators
	UnknownCallMicroUSD = 10_000          // charged when the cost of a call is unknown
	MaxFailureStreak    = 3               // failures in a row before degraded
)
