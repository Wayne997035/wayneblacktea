package operator

import "time"

// Manifest is fixed in code; nothing can change it at run time.
type Manifest struct {
	Key          string   `json:"-"`
	Version      int      `json:"-"`
	Objective    string   `json:"objective"`
	Schedule     Schedule `json:"schedule"`
	Capabilities []string `json:"capabilities"`
	Budget       Budget   `json:"budget"`
}

// Schedule is one slot a week.
type Schedule struct {
	Weekday  int    `json:"weekday"` // 0 is Sunday
	Hour     int    `json:"hour"`
	Minute   int    `json:"minute"`
	Timezone string `json:"timezone"`
}

// Budget is the limits of one run, as shown to the user.
type Budget struct {
	MaxInputChars      int   `json:"max_input_chars"`
	MaxCalls           int   `json:"max_calls"`
	MaxCostMicroUSD    int64 `json:"max_cost_micro_usd"`
	MaxDurationSeconds int   `json:"max_duration_seconds"`
}

const (
	proposeKnowledge = "propose_knowledge"
	proposePlaybook  = "propose_playbook"
)

// Manifests returns a new copy of the operators, in display order. [F1224-591]
func Manifests() []Manifest {
	return []Manifest{
		newManifest(KeyActivityReview, time.Saturday, 23,
			"Turn the last 7 days of activity and decisions into knowledge proposals", proposeKnowledge),
		newManifest(KeyActivityDigest, time.Saturday, 23,
			"Merge the last 30 days of activity into one knowledge proposal per source", proposeKnowledge),
		newManifest(KeyKnowledgeDigest, time.Sunday, 1,
			"Merge knowledge items that share tags into one proposal per group", proposeKnowledge),
		newManifest(KeyPlaybookReview, time.Sunday, 3,
			"Draft playbook proposals from the last 30 days of decisions", proposePlaybook),
	}
}

func newManifest(key string, day time.Weekday, hour int, objective, capability string) Manifest {
	return Manifest{
		Key:          key,
		Version:      1,
		Objective:    objective,
		Schedule:     Schedule{Weekday: int(day), Hour: hour, Timezone: "Asia/Taipei"},
		Capabilities: []string{capability},
		Budget: Budget{
			MaxInputChars:      MaxInputRunes,
			MaxCalls:           MaxCalls,
			MaxCostMicroUSD:    MaxRunMicroUSD,
			MaxDurationSeconds: int(MaxRunDuration / time.Second),
		},
	}
}

// taipei has no daylight saving time, so a fixed offset is exact.
var taipei = time.FixedZone("Asia/Taipei", 8*60*60)

// nextSlot returns the first slot strictly later than after, in UTC.
// [F1224-591]
func nextSlot(s Schedule, after time.Time) time.Time {
	local := after.In(taipei)
	slot := time.Date(local.Year(), local.Month(), local.Day(), s.Hour, s.Minute, 0, 0, taipei)
	slot = slot.AddDate(0, 0, (s.Weekday-int(slot.Weekday())+7)%7)
	if !slot.After(after) {
		slot = slot.AddDate(0, 0, 7)
	}
	return slot.UTC()
}
