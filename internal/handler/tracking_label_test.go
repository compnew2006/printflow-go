package handler

import "testing"

// Arabic plural for the overdue flag: يوم / يومين / أيام (3-10) /
// يوم (11+) — never «متأخر 3 يوم».
func TestOverdueLabelPlural(t *testing.T) {
	cases := map[int]string{
		1:  "متأخر يوم",
		2:  "متأخر يومين",
		3:  "متأخر 3 أيام",
		5:  "متأخر 5 أيام",
		10: "متأخر 10 أيام",
		11: "متأخر 11 يوم",
		30: "متأخر 30 يوم",
	}
	for days, want := range cases {
		if got := overdueLabel(days); got != want {
			t.Errorf("overdueLabel(%d) = %q, want %q", days, got, want)
		}
	}
}
