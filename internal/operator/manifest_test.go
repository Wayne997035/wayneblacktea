package operator

import (
	"testing"
	"time"
)

// [F1224-591] Each of the four slots, one second before, at and after it, and
// the two cases where the UTC date is not the Taipei date.
func TestOperatorSchedule_NextSlot(t *testing.T) {
	tpe := time.FixedZone("tpe", 8*60*60)
	at := func(day, hour, minute, second int) time.Time {
		return time.Date(2027, 1, day, hour, minute, second, 0, tpe)
	}
	// 2027-01-02 is a Saturday, 2027-01-03 a Sunday.
	want := map[string]time.Time{
		KeyActivityReview:  at(2, 23, 0, 0),
		KeyActivityDigest:  at(2, 23, 0, 0),
		KeyKnowledgeDigest: at(3, 1, 0, 0),
		KeyPlaybookReview:  at(3, 3, 0, 0),
	}
	ms := Manifests()
	if len(ms) != len(want) {
		t.Fatalf("manifests = %d, want %d", len(ms), len(want))
	}
	check := func(name string, s Schedule, after, slot time.Time) {
		t.Helper()
		got := nextSlot(s, after)
		if !got.Equal(slot) || got.Location() != time.UTC {
			t.Errorf("%s: nextSlot(%s) = %s, want %s in UTC", name, after, got, slot.UTC())
		}
	}
	for _, m := range ms {
		slot := want[m.Key]
		check(m.Key+" before", m.Schedule, slot.Add(-time.Second), slot)
		check(m.Key+" exactly", m.Schedule, slot, slot.AddDate(0, 0, 7))
		check(m.Key+" after", m.Schedule, slot.Add(time.Second), slot.AddDate(0, 0, 7))
	}
	// Saturday 16:30 UTC is already Sunday 00:30 in Taipei.
	check("utc saturday", ms[2].Schedule, time.Date(2027, 1, 2, 16, 30, 0, 0, time.UTC), at(3, 1, 0, 0))
	// Sunday 00:30 in Taipei is past the Saturday 23:00 slot, still Saturday in UTC.
	check("taipei sunday", ms[0].Schedule, at(3, 0, 30, 0), at(9, 23, 0, 0))
}

// [F1224-591] The manifests are fresh copies in a fixed order, and their budget
// is the limits of limits.go.
func TestOperatorManifests(t *testing.T) {
	ms := Manifests()
	keys := []string{KeyActivityReview, KeyActivityDigest, KeyKnowledgeDigest, KeyPlaybookReview}
	budget := Budget{MaxInputChars: 40_000, MaxCalls: 5, MaxCostMicroUSD: 30_000, MaxDurationSeconds: 300}
	for i, m := range ms {
		if m.Key != keys[i] || m.Version != 1 || m.Budget != budget || m.Schedule.Timezone != "Asia/Taipei" {
			t.Errorf("manifest %d = %+v", i, m)
		}
	}
	ms[0].Capabilities[0] = "changed"
	ms[0].Key = "changed"
	if again := Manifests()[0]; again.Key != KeyActivityReview || again.Capabilities[0] != "propose_knowledge" {
		t.Errorf("a caller changed the manifests: %+v", again)
	}
}
