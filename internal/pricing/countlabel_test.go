package pricing_test

import (
	"testing"

	"printflow-go/internal/pricing"
)

func TestArabicCountLabelForms(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{
		{1, "1 نسخة"}, {2, "2 نسختان"}, {3, "3 نسخ"}, {10, "10 نسخ"},
		{11, "11 نسخة"}, {30, "30 نسخة"},
	} {
		if got := pricing.ArabicCountLabel(c.n, "نسخة", "نسختان", "نسخ"); got != c.want {
			t.Errorf("ArabicCountLabel(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}
