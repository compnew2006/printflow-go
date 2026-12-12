// Package money holds the piaster money helpers (ADR-1).
//
// Money is int64 piasters everywhere — no float anywhere in this package.
package money

import "fmt"

// Piaster is an amount of money in piasters (1 EGP = 100 piasters).
type Piaster int64

// RoundHalfUp returns n/d rounded half away from zero. d must be > 0.
func RoundHalfUp(n, d int64) int64 {
	q := n / d
	r := n % d
	if r == 0 {
		return q
	}
	// Round half away from zero: |r| >= d-|r| is equivalent to 2|r| >= d
	// without overflowing for large |r|.
	if r > 0 {
		if r >= d-r {
			return q + 1
		}
		return q
	}
	if -r >= d+r {
		return q - 1
	}
	return q
}

// String formats the amount as EGP with two decimal places,
// e.g. Piaster(124351).String() == "1243.51" and Piaster(0).String() == "0.00".
func (p Piaster) String() string {
	neg := p < 0
	abs := uint64(p)
	if neg {
		abs = -abs
	}
	out := fmt.Sprintf("%d.%02d", abs/100, abs%100)
	if neg {
		return "-" + out
	}
	return out
}
