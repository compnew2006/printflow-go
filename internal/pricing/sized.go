package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// Sized pricing (EgyPrint item 3): by-size lines on invoice drafts
// and quotations. Both functions REUSE OutdoorCost (area x price x
// qty, half-up piasters, overflow-guarded) — there is no second area
// formula. Dimensions arrive in centimetres (how sizes are quoted at
// the counter); money is int64 piasters throughout.

// AreaCost costs qty pieces of lengthCm x widthCm at pricePerSqM
// piasters per m²:
//
//	cost = qty x max(lengthCm x widthCm / 10000, minAreaM2) x pricePerSqM
//
// minAreaM2 is the optional minimum billable area per piece (0 = none).
// Exact example: AreaCost(200, 100, 5000, 2, 0) = 20000 piasters.
func AreaCost(lengthCm, widthCm float64, pricePerSqM money.Piaster, qty int, minAreaM2 float64) (money.Piaster, error) {
	if !(lengthCm > 0) || !(widthCm > 0) || math.IsInf(lengthCm, 0) || math.IsInf(widthCm, 0) {
		return 0, fmt.Errorf("pricing: sized dimensions must be > 0 cm, got %gx%g", lengthCm, widthCm)
	}
	if minAreaM2 < 0 || math.IsInf(minAreaM2, 0) || math.IsNaN(minAreaM2) {
		return 0, fmt.Errorf("pricing: minimum billable area must be >= 0, got %g", minAreaM2)
	}
	areaM2 := lengthCm * widthCm / 10_000
	if minAreaM2 > areaM2 {
		// Bill the minimum: a minAreaM2 x 1m rectangle through the
		// same OutdoorCost composition.
		return OutdoorCost(minAreaM2, 1, pricePerSqM, qty)
	}
	return OutdoorCost(lengthCm/100, widthCm/100, pricePerSqM, qty)
}

// LinearCost costs qty pieces of lengthCm at pricePerLinearM piasters
// per linear metre (roll goods: DTF, vinyl):
//
//	cost = qty x (lengthCm / 100) x pricePerLinearM
//
// via OutdoorCost(lengthM, 1, ...) so rounding/overflow match area.
func LinearCost(lengthCm float64, pricePerLinearM money.Piaster, qty int) (money.Piaster, error) {
	if !(lengthCm > 0) || math.IsInf(lengthCm, 0) {
		return 0, fmt.Errorf("pricing: linear length must be > 0 cm, got %g", lengthCm)
	}
	return OutdoorCost(lengthCm/100, 1, pricePerLinearM, qty)
}
