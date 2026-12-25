package agenteval

import "testing"

func TestCitedEventID(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   int64
		found  bool
	}{
		{"The cap is 30 seconds.\nevidence: 42", 42, true},
		{"evidence: 7 ... later corrected, evidence: 9", 9, true},
		{"Evidence: #12", 12, true},
		{"the decision is final", 0, false},
		{"no digits here evidence: none", 0, false},
	} {
		id, found := CitedEventID(tc.answer)
		if found != tc.found || id != tc.want {
			t.Errorf("CitedEventID(%q) = (%d, %v), want (%d, %v)", tc.answer, id, found, tc.want, tc.found)
		}
	}
}
