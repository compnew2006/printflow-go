// Package pricing is the shared pricing pipeline: cost → profit →
// discount → VAT, in that order. Money is int64 piasters throughout —
// float appears only for physical dimensions in centimetres, never money.
package pricing

import (
	"errors"

	"printflow-go/internal/money"
)

// Line is one priced cost line.
type Line struct {
	Label string
	Cost  money.Piaster
}

// ErrNegativeProfit is returned by Total when profitPct is negative.
// The profit floor is 0%: negative profit is rejected, never clamped.
var ErrNegativeProfit = errors.New("pricing: profit percentage must be >= 0")

// Total applies the pricing pipeline to cost:
//
//	afterProfit = cost + RoundHalfUp(cost*profitPct, 100)
//	net         = afterProfit - discount, with discount clamped to [0, afterProfit]
//	vat         = RoundHalfUp(net*vatPct, 100)
//	grand       = net + vat
//
// VAT is charged on the discounted net. profitPct must be >= 0;
// a negative value returns ErrNegativeProfit.
func Total(cost money.Piaster, profitPct int, discount money.Piaster, vatPct int) (afterProfit, net, vat, grand money.Piaster, err error) {
	if profitPct < 0 {
		return 0, 0, 0, 0, ErrNegativeProfit
	}
	afterProfit = cost + money.Piaster(money.RoundHalfUp(int64(cost)*int64(profitPct), 100))
	if discount < 0 {
		discount = 0
	}
	if discount > afterProfit {
		discount = afterProfit
	}
	net = afterProfit - discount
	vat = money.Piaster(money.RoundHalfUp(int64(net)*int64(vatPct), 100))
	grand = net + vat
	return afterProfit, net, vat, grand, nil
}
