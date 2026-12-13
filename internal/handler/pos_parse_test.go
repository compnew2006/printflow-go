package handler

import "testing"

// TestParsePercentBpsRejectsSigns: a leading + (or any sign) is not
// a percent the form accepts — strconv.Atoi alone would take it.
func TestParsePercentBpsRejectsSigns(t *testing.T) {
	for raw, want := range map[string]int{"": 0, "2": 200, "2.5": 250, " 2.50 ": 250, "0.05": 5, "100": 10000} {
		if got, ok := parsePercentBps(raw); !ok || got != want {
			t.Fatalf("parsePercentBps(%q) = %d,%v want %d,true", raw, got, ok, want)
		}
	}
	for _, raw := range []string{"+2.5", "2.+5", "-1", "2.555", ".5", "2.", "abc", "2,5"} {
		if got, ok := parsePercentBps(raw); ok {
			t.Fatalf("parsePercentBps(%q) = %d,true want refusal", raw, got)
		}
	}
}
