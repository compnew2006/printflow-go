package money_test

import (
	"math"
	"math/big"
	"testing"

	"printflow-go/internal/money"
)

// FuzzRoundHalfUp checks RoundHalfUp against an exact big.Int oracle
// (half away from zero) over the full int64 range, including the
// neighbourhood of MaxInt64/MinInt64 where the r >= d-r trick earns
// its keep.
func FuzzRoundHalfUp(f *testing.F) {
	f.Add(int64(0), int64(100))
	f.Add(int64(150), int64(100))
	f.Add(int64(-150), int64(100))
	f.Add(int64(math.MaxInt64), int64(100))
	f.Add(int64(math.MinInt64), int64(100))
	f.Add(int64(math.MaxInt64), int64(math.MaxInt64))
	f.Add(int64(124351), int64(100))
	f.Fuzz(func(t *testing.T, n, d int64) {
		if d <= 0 {
			t.Skip()
		}
		got := money.RoundHalfUp(n, d)
		// Oracle: q = trunc(n/d), r = n - q*d; round away from zero
		// iff 2|r| >= d. big.Int keeps every step exact.
		bn, bd := big.NewInt(n), big.NewInt(d)
		q, r := new(big.Int).QuoRem(bn, bd, new(big.Int))
		twoR := new(big.Int).Abs(r)
		twoR.Lsh(twoR, 1)
		if twoR.Cmp(bd) >= 0 {
			if n >= 0 {
				q.Add(q, big.NewInt(1))
			} else {
				q.Sub(q, big.NewInt(1))
			}
		}
		if !q.IsInt64() {
			t.Fatalf("oracle out of int64 for n=%d d=%d", n, d)
		}
		if want := q.Int64(); got != want {
			t.Fatalf("RoundHalfUp(%d, %d) = %d, want %d", n, d, got, want)
		}
	})
}
