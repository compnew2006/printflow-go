// Package money holds the piaster money helpers (ADR-1).
//
// Money is int64 piasters everywhere — no float anywhere in this package.
package money

import (
	"fmt"
	"math/big"
)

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

// RateMicroUnit is the identity exchange rate: 1.000000 base units
// per foreign unit, in micro units.
const RateMicroUnit = 1000000

// ConvertMinor converts an amount in a foreign currency's minor
// units (2 decimals, like Piaster) to base-currency minor units at
// rateMicro (base units per foreign unit x 1e6; USD at 50.25
// EGP/USD = 50250000): RoundHalfUp(amount * rateMicro, 1e6), half
// away from zero — the same rounding as VAT/discount/profit.
// Example: 114.00 USD (11400) at 50250000 -> 572850 piasters
// (5,728.50 EGP). big.Int keeps the product exact for any int64
// amount and rate; this is the ONE conversion function — SQL
// balance expressions mirror it and are exact while
// amount*rateMicro < 9.22e18 (at 50 EGP/USD, amounts under
// ~1.8 billion USD).
func ConvertMinor(amount Piaster, rateMicro int64) Piaster {
	if rateMicro == RateMicroUnit {
		return amount
	}
	neg := amount < 0
	abs := int64(amount)
	if neg {
		abs = -abs
	}
	prod := new(big.Int).Mul(big.NewInt(abs), big.NewInt(rateMicro))
	prod.Add(prod, big.NewInt(RateMicroUnit/2))
	prod.Quo(prod, big.NewInt(RateMicroUnit))
	out := prod.Int64()
	if neg {
		out = -out
	}
	return Piaster(out)
}
