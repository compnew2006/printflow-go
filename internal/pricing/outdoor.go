package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// Outdoor dimensions are scaled to integer 0.1mm units so the whole
// composition stays in int64 piasters (money is never float; the
// dimensions themselves are physical sizes, so float64 metres in is
// correct). A dimension below that resolution is an error, never a
// silent zero area.
const (
	outdoorUnitsPerMetre = 10_000 // 0.1mm units per metre
	outdoorMaxDimensionM = 1_000_000
)

// OutdoorCost costs an outdoor/indoor or DTF job as area x price x qty:
//
//	cost = RoundHalfUp(widthM x heightM x pricePerSqM x qty)
//
// rounded half-up to whole piasters via money.RoundHalfUp. The result
// is a COST before profit — feed it to Total for profit/discount/VAT;
// none of those are applied here.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only "per metre/area" for outdoor/indoor and DTF,
// so this implements the basis maths only and invents no extra terms.
// The Stage 4 checkpoint must confirm from the original, and this
// function and its test must be updated if any answer differs:
//   - Is there a minimum billable area?
//   - Is the area (or each dimension) rounded up, e.g. to whole or
//     half metres, before pricing?
//   - Is DTF charged per square metre like outdoor/indoor, or per
//     linear metre of roll — and if per linear metre, what roll width
//     converts a job size to metres consumed?
//
// widthM and heightM must be positive and finite, qty must be > 0, and
// pricePerSqM must be >= 0 (zero is allowed: a free job costs 0).
// Inputs whose composition could overflow int64 piasters are rejected
// by checking with division before each multiplication, never wrapped.
func OutdoorCost(widthM, heightM float64, pricePerSqM money.Piaster, qty int) (money.Piaster, error) {
	if !(widthM > 0) || !(heightM > 0) || math.IsInf(widthM, 0) || math.IsInf(heightM, 0) {
		return 0, fmt.Errorf("pricing: outdoor dimensions must be > 0, got %gx%g m", widthM, heightM)
	}
	if widthM > outdoorMaxDimensionM || heightM > outdoorMaxDimensionM {
		return 0, fmt.Errorf("pricing: outdoor dimensions must be <= %d m, got %gx%g m",
			outdoorMaxDimensionM, widthM, heightM)
	}
	if qty <= 0 {
		return 0, fmt.Errorf("pricing: outdoor qty must be > 0, got %d", qty)
	}
	if pricePerSqM < 0 {
		return 0, fmt.Errorf("pricing: outdoor price per square metre must be >= 0, got %d", pricePerSqM)
	}

	width := int64(math.Round(widthM * outdoorUnitsPerMetre))
	height := int64(math.Round(heightM * outdoorUnitsPerMetre))
	if width == 0 || height == 0 {
		return 0, fmt.Errorf("pricing: outdoor dimensions %gx%g m are below the 0.1mm resolution", widthM, heightM)
	}
	if pricePerSqM == 0 {
		return 0, nil
	}

	// Area as an exact fraction: numerator/denominator square metres.
	// Reduce it before multiplying by price and qty so the overflow
	// checks below reject only compositions that genuinely cannot fit
	// (or come within the denominator of not fitting).
	if width > math.MaxInt64/height {
		return 0, errOutdoorOverflow(widthM, heightM, pricePerSqM, qty)
	}
	numerator := width * height
	denominator := int64(outdoorUnitsPerMetre) * outdoorUnitsPerMetre
	if g := gcd64(numerator, denominator); g > 1 {
		numerator /= g
		denominator /= g
	}

	if numerator > math.MaxInt64/int64(pricePerSqM) {
		return 0, errOutdoorOverflow(widthM, heightM, pricePerSqM, qty)
	}
	numerator *= int64(pricePerSqM)
	if numerator > math.MaxInt64/int64(qty) {
		return 0, errOutdoorOverflow(widthM, heightM, pricePerSqM, qty)
	}
	numerator *= int64(qty)

	// RoundHalfUp cannot overflow here: numerator <= MaxInt64, and
	// when denominator > 1 the quotient is at most MaxInt64/2.
	return money.Piaster(money.RoundHalfUp(numerator, denominator)), nil
}

func errOutdoorOverflow(widthM, heightM float64, pricePerSqM money.Piaster, qty int) error {
	return fmt.Errorf("pricing: outdoor cost for %gx%g m at %d piasters/m² x %d exceeds the maximum allowed amount",
		widthM, heightM, pricePerSqM, qty)
}

// gcd64 returns the greatest common divisor of two positive integers.
func gcd64(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}
