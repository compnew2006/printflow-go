package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// Laser minutes are scaled to integer micro-minutes so the whole
// composition stays in int64 piasters (money is never float; the
// duration itself is a physical quantity, so float64 minutes in is
// correct). A duration below that resolution is an error, never a
// silent zero cost.
const laserUnitsPerMinute = 1_000_000

// laserMaterials are the materials the audit records for laser work.
// The material is validated against this list and recorded by the
// caller; it has no price effect here (see LaserCost).
var laserMaterials = map[string]bool{
	"أكريليك": true,
	"MDF":     true,
	"خشب":     true,
	"جلد":     true,
	"زجاج":    true,
	"معدن":    true,
}

// LaserCost costs a laser job as minutes x price per minute:
//
//	cost = RoundHalfUp(minutes x pricePerMinute)
//
// rounded half-up to whole piasters via money.RoundHalfUp. The
// result is a COST before profit — feed it to Total for
// profit/discount/VAT; none of those are applied here.
//
// material must be one of أكريليك، MDF، خشب، جلد، زجاج، معدن; an
// unknown material is an error. The material is validated/recorded
// only — it does not change the price here, and no material price
// table is invented.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only that laser (CO2/fibre) is priced by
// time/cut length over those materials, so this implements the
// basis maths only and invents no extra terms. The Stage 4
// checkpoint must confirm from the original, and this function and
// its test must be updated if any answer differs:
//   - Is it priced per minute, per cm of cut length, or both?
//   - Is there a material price table (does material change price)?
//   - Is there a setup fee or a minimum charge/minimum minutes?
//
// minutes must be positive and finite and pricePerMinute must be
// >= 0 (zero is allowed: a free job costs 0). Inputs whose
// composition could overflow int64 piasters are rejected by
// checking with division before multiplying, never wrapped.
func LaserCost(minutes float64, pricePerMinute money.Piaster, material string) (money.Piaster, error) {
	if !(minutes > 0) || math.IsInf(minutes, 0) {
		return 0, fmt.Errorf("pricing: laser minutes must be > 0, got %g", minutes)
	}
	if pricePerMinute < 0 {
		return 0, fmt.Errorf("pricing: laser price per minute must be >= 0, got %d", pricePerMinute)
	}
	if !laserMaterials[material] {
		return 0, fmt.Errorf("pricing: laser material %q is not one of أكريليك، MDF، خشب، جلد، زجاج، معدن", material)
	}
	if pricePerMinute == 0 {
		return 0, nil
	}
	// Reject before scaling: minutes x units must stay inside int64.
	if minutes > float64(math.MaxInt64)/laserUnitsPerMinute {
		return 0, errLaserOverflow(minutes, pricePerMinute)
	}
	scaled := int64(math.Round(minutes * laserUnitsPerMinute))
	// float64(math.MaxInt64) rounds up to 2^63, so minutes exactly
	// at the guard bound above passes it and the conversion wraps
	// to math.MinInt64. A negative scaled value is that wrap —
	// reject it as overflow, never let it become a negative cost.
	if scaled < 0 {
		return 0, errLaserOverflow(minutes, pricePerMinute)
	}
	if scaled == 0 {
		return 0, fmt.Errorf("pricing: laser minutes %g are below the micro-minute resolution", minutes)
	}

	// Duration as an exact fraction: numerator/denominator minutes.
	// Reduce it before multiplying by price so the overflow check
	// below rejects only compositions that genuinely cannot fit (or
	// come within the denominator of not fitting).
	numerator := scaled
	denominator := int64(laserUnitsPerMinute)
	if g := gcd64(numerator, denominator); g > 1 {
		numerator /= g
		denominator /= g
	}
	if numerator > math.MaxInt64/int64(pricePerMinute) {
		return 0, errLaserOverflow(minutes, pricePerMinute)
	}
	numerator *= int64(pricePerMinute)

	// RoundHalfUp cannot overflow here: numerator <= MaxInt64, and
	// when denominator > 1 the quotient is at most MaxInt64/2.
	return money.Piaster(money.RoundHalfUp(numerator, denominator)), nil
}

func errLaserOverflow(minutes float64, pricePerMinute money.Piaster) error {
	return fmt.Errorf("pricing: laser cost for %g minutes at %d piasters/minute exceeds the maximum allowed amount",
		minutes, pricePerMinute)
}
