package store

import (
	"math/big"
	"testing"
)

// FuzzBOMSheets checks bomSheets against an exact rational oracle:
// sheets is the smallest positive integer >= the theoretical
// consumption with waste, or ok=false when a needed dimension is
// absent / the result cannot fit int64. Never zero, never negative,
// never a silent under-deduction.
func FuzzBOMSheets(f *testing.F) {
	// 0.5 sheet/unit + 10% waste x 100 units = 55 sheets exactly.
	f.Add(uint8(1), int64(5000), 10, int64(100), int64(0), int64(0))
	f.Add(uint8(0), int64(10000), 0, int64(1), int64(0), int64(0))
	f.Add(uint8(2), int64(10000), 5, int64(10), int64(700), int64(1000))
	f.Add(uint8(3), int64(2500), 0, int64(4), int64(1500), int64(0))
	f.Fuzz(func(t *testing.T, basisIdx uint8, qtyX10000 int64, wastePct int,
		lineQty, lengthMM, widthMM int64) {
		bases := []string{BOMBasisFixed, BOMBasisPerUnit, BOMBasisPerM2, BOMBasisPerLinear, "unknown"}
		basis := bases[int(basisIdx)%len(bases)]
		sheets, ok := bomSheets(basis, qtyX10000, wastePct, lineQty, lengthMM, widthMM)

		// Oracle: num/den = qtyX10000/10000 * multiplier * (100+waste)/100.
		multNum, multDen := big.NewInt(1), big.NewInt(1)
		needDims := false
		switch basis {
		case BOMBasisFixed:
		case BOMBasisPerUnit:
			multNum.SetInt64(lineQty)
		case BOMBasisPerM2:
			if lengthMM <= 0 || widthMM <= 0 {
				needDims = true
			}
			multNum.SetInt64(lineQty)
			multNum.Mul(multNum, big.NewInt(lengthMM))
			multNum.Mul(multNum, big.NewInt(widthMM))
			multDen.SetInt64(1_000_000)
		case BOMBasisPerLinear:
			if lengthMM <= 0 {
				needDims = true
			}
			multNum.SetInt64(lineQty)
			multNum.Mul(multNum, big.NewInt(lengthMM))
			multDen.SetInt64(1000)
		default:
			needDims = true
		}
		if needDims {
			if ok {
				t.Fatalf("bomSheets(%q,...) ok with missing dims/unknown basis: %d", basis, sheets)
			}
			return
		}
		num := big.NewInt(qtyX10000)
		num.Mul(num, multNum)
		num.Mul(num, big.NewInt(int64(100+wastePct)))
		den := big.NewInt(10_000)
		den.Mul(den, multDen)
		den.Mul(den, big.NewInt(100))
		// Ceil for possibly-negative num: Go QuoRem truncates toward
		// zero, which already is ceil when num < 0.
		q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
		if rem.Sign() > 0 {
			q.Add(q, big.NewInt(1))
		}
		wantOK := q.IsInt64() && q.Int64() > 0
		if ok != wantOK {
			t.Fatalf("bomSheets(%q,%d,%d,%d,%d,%d) ok=%v sheets=%d, want ok=%v q=%s",
				basis, qtyX10000, wastePct, lineQty, lengthMM, widthMM, ok, sheets, wantOK, q)
		}
		if ok && sheets != q.Int64() {
			t.Fatalf("bomSheets(%q,%d,%d,%d,%d,%d) = %d, want %s",
				basis, qtyX10000, wastePct, lineQty, lengthMM, widthMM, sheets, q)
		}
	})
}
