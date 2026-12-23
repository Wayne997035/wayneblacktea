package redact

import (
	"strings"
	"testing"
)

// [F1223-90] The number of passes ForLLM needs does not grow with the text, so
// its time stays linear. A placeholder holds a ":", which makes the "://" before
// it match in the next pass; a row of them must not take one pass each.
func TestForLLM_RoundsDoNotGrow(t *testing.T) {
	const most = 3
	passes := func(s string) int {
		for n := 1; ; n++ {
			next := redactOnce(s)
			if next == s || n > most {
				return n
			}
			s = next
		}
	}
	for _, tc := range []struct{ head, mid, tail string }{
		{"://", "a:b@c", "/@h"},
		{"://", "to" + "ken=z'@h", "/@h"},
		{"://", "Bea" + "rer z", "@h/@h"},
		{"://", "u", "x:///@h"},
		{"://://", "a:b@c", "a:b@c/"},
	} {
		for _, n := range []int{50, 400} {
			in := strings.Repeat(tc.head, n) + tc.mid + strings.Repeat(tc.tail, n)
			if got := passes(in); got > most {
				t.Errorf("%q x%d + %q + %q x%d needs more than %d passes", tc.head, n, tc.mid, tc.tail, n, most)
			}
		}
	}
}
