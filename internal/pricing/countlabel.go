package pricing

import "fmt"

// ArabicCountLabel renders "N <noun>" with the Arabic count form:
// singular for 1 (1 عمود), dual for 2 (2 عمودان), plural for 3-10
// (4 أعمدة), singular again for 11+ (12 صف). one is both the 1 and
// the 11+ form for the nouns used here (عمود/صف/قطعة/نسخة/فرخ…).
func ArabicCountLabel(n int, one, two, few string) string {
	switch {
	case n == 2:
		return fmt.Sprintf("%d %s", n, two)
	case n >= 3 && n <= 10:
		return fmt.Sprintf("%d %s", n, few)
	default: // 1 and 11+
		return fmt.Sprintf("%d %s", n, one)
	}
}
