package pricing

import (
	"fmt"
	"math"

	"printflow-go/internal/money"
)

// DirectSaleCost costs a direct-sale product as qty x the unit price
// of the tier covering that quantity:
//
//	cost = qty x tierPrice
//
// It reuses PriceTier from digital pricing, but here the fields
// mean quantity bounds and a per-unit price: MinSheets/MaxSheets
// are the inclusive quantity range (MaxSheets == 0 is the
// open-ended top tier, applying to any qty >= MinSheets, and then
// MinSheets must be >= 1 — so a zero-value PriceTier{} is invalid,
// never a silent zero price) and PricePerSheet is the price per
// unit. The first tier covering qty wins, as in DigitalCost.
//
// The result is a COST before profit — feed it to Total for
// profit/discount/VAT; none of those are applied here.
//
// [يحتاج تحققًا] The exact formula is unconfirmed: the audit of the
// original records only that direct-sale products have tiered
// prices (7 products, profit % verified e.g. 81.82%), so this
// implements the basis maths only and invents no extra terms. The
// Stage 4 checkpoint must confirm from the original, and this
// function and its test must be updated if any answer differs:
//   - Is the tier selected by quantity (as here)?
//   - Is stock deducted on sale?
//
// qty must be > 0 and every tier must be valid (price >= 0, range
// as above; an explicit zero price is a free product and costs 0).
// A quantity no tier covers is an error, never priced at 0.
// Inputs whose composition could overflow int64 piasters are
// rejected by checking with division before multiplying, never
// wrapped.
func DirectSaleCost(qty int, tiers []PriceTier) (money.Piaster, error) {
	if qty <= 0 {
		return 0, fmt.Errorf("pricing: direct-sale qty must be > 0, got %d", qty)
	}
	for _, tier := range tiers {
		if tier.PricePerSheet < 0 {
			return 0, fmt.Errorf("pricing: direct-sale tier %d-%d unit price must be >= 0, got %d",
				tier.MinSheets, tier.MaxSheets, tier.PricePerSheet)
		}
		if tier.MinSheets < 0 || tier.MaxSheets < 0 || (tier.MaxSheets == 0 && tier.MinSheets < 1) || (tier.MaxSheets != 0 && tier.MaxSheets < tier.MinSheets) {
			return 0, fmt.Errorf("pricing: direct-sale tier range %d-%d is invalid",
				tier.MinSheets, tier.MaxSheets)
		}
	}

	var unitPrice money.Piaster
	found := false
	for _, tier := range tiers {
		if qty >= tier.MinSheets && (tier.MaxSheets == 0 || qty <= tier.MaxSheets) {
			unitPrice = tier.PricePerSheet
			found = true
			break // first matching tier wins
		}
	}
	if !found {
		return 0, fmt.Errorf("pricing: no direct-sale price tier covers qty %d", qty)
	}
	if unitPrice == 0 {
		return 0, nil
	}
	if int64(qty) > math.MaxInt64/int64(unitPrice) {
		return 0, fmt.Errorf("pricing: direct-sale cost for %d units at %d piasters exceeds the maximum allowed amount",
			qty, unitPrice)
	}
	return money.Piaster(int64(qty) * int64(unitPrice)), nil
}
