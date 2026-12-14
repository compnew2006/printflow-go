// Catalog product tabs backend: ready sizes + availability toggle
// over the existing pos_products row (no parallel product table).
package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

func TestCatalogProductReadySizesAndAvailability(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := store.NewStore(db, limits.Limits{MaxBranches: 3})
	sc := store.BranchScope{BranchID: 1}
	if _, err := db.Exec(`INSERT INTO branches (public_id, name) VALUES ('000000000000000000000002', 'الفرع الثاني')`); err != nil {
		t.Fatal(err)
	}

	prod, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "بانر كتالوج", Kind: store.POSProductArea, Price: 5000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Ready size without a price override: effective price is the
	// area price x size (50.00/m² x 2x1m = 100.00 EGP).
	size, err := s.CreateReadySize(ctx, prod.PublicID, store.ReadySize{
		Label: "كبير", WidthMM: 2000, HeightMM: 1000,
	}, sc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := size.EffectivePrice(prod); got != money.Piaster(10000) {
		t.Fatalf("effective ready-size price = %v, want 10000 piasters", got)
	}
	// Duplicate label on the same product is refused.
	if _, err := s.CreateReadySize(ctx, prod.PublicID, store.ReadySize{
		Label: "كبير", WidthMM: 1000, HeightMM: 1000,
	}, sc, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("duplicate ready size err = %v, want validation", err)
	}
	// Bad dimensions are refused.
	if _, err := s.CreateReadySize(ctx, prod.PublicID, store.ReadySize{
		Label: "صفر", WidthMM: 0, HeightMM: 1000,
	}, sc, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("zero-width ready size err = %v, want validation", err)
	}
	// Foreign branch cannot see or extend the product.
	foreign := store.BranchScope{BranchID: 2}
	if _, err := s.GetCatalogProduct(ctx, prod.PublicID, foreign); !errors.Is(err, store.ErrPOSNotFound) {
		t.Fatalf("foreign get err = %v, want ErrPOSNotFound", err)
	}
	if _, err := s.CreateReadySize(ctx, prod.PublicID, store.ReadySize{
		Label: "غريب", WidthMM: 100, HeightMM: 100,
	}, foreign, 1); !errors.Is(err, store.ErrPOSNotFound) {
		t.Fatalf("foreign ready size err = %v, want ErrPOSNotFound", err)
	}

	sizes, err := s.ListReadySizes(ctx, prod.PublicID, sc)
	if err != nil || len(sizes) != 1 || sizes[0].PublicID != size.PublicID {
		t.Fatalf("sizes = %+v err %v, want the one size", sizes, err)
	}

	// Price override wins over the computed area price.
	override := money.Piaster(7777)
	small, err := s.CreateReadySize(ctx, prod.PublicID, store.ReadySize{
		Label: "صغير", WidthMM: 500, HeightMM: 500, Price: &override,
	}, sc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := small.EffectivePrice(prod); got != override {
		t.Fatalf("override price = %v, want %v", got, override)
	}

	// Update details/prices in place (same row, branch unchanged).
	trade := money.Piaster(4500)
	updated, err := s.UpdatePOSProduct(ctx, prod.PublicID, store.POSProduct{
		Name: "بانر محدث", Kind: store.POSProductArea, Price: 6000,
		PriceTrade: &trade, MinAreaM2: 0.5,
	}, sc, 1)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "بانر محدث" || updated.Price != 6000 || updated.BranchID != 1 {
		t.Fatalf("updated = %+v", updated)
	}

	// Availability off: gone from POS grid, price resolve and shop;
	// still listed in the catalog (so it can be turned back on).
	if err := s.SetPOSProductActive(ctx, prod.PublicID, false, sc, 1); err != nil {
		t.Fatal(err)
	}
	grid, err := s.ListPOSProducts(ctx, sc, "بانر محدث")
	if err != nil || len(grid) != 0 {
		t.Fatalf("POS grid after availability off = %+v err %v, want empty", grid, err)
	}
	if _, err := s.ResolveCatalogPrice(ctx, store.POSSourceProduct, prod.PublicID, store.PriceLevelRetail, 1); !errors.Is(err, store.ErrPOSNotFound) {
		t.Fatalf("resolve unavailable err = %v, want ErrPOSNotFound", err)
	}
	shop, err := s.ListShopProducts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range shop {
		if sp.Product.PublicID == prod.PublicID {
			t.Fatalf("unavailable product in shop list: %+v", sp)
		}
	}
	catalog, err := s.ListCatalogProducts(ctx, sc)
	if err != nil || len(catalog) != 1 || catalog[0].Active {
		t.Fatalf("catalog = %+v err %v, want the inactive product listed", catalog, err)
	}

	// Back on: shop lists it with its ready sizes.
	if err := s.SetPOSProductActive(ctx, prod.PublicID, true, sc, 1); err != nil {
		t.Fatal(err)
	}
	shop, err = s.ListShopProducts(ctx)
	if err != nil || len(shop) != 1 || len(shop[0].Sizes) != 2 {
		t.Fatalf("shop = %+v err %v, want product with 2 sizes", shop, err)
	}

	// Per-level override + size availability (variant workflow):
	// trade override wins at trade level; an inactive size leaves
	// the shop but stays in the catalog list.
	tradeSize := money.Piaster(6666)
	if _, err := s.CreateReadySize(ctx, prod.PublicID, store.ReadySize{
		Label: "تجاري", WidthMM: 1000, HeightMM: 1000, PriceTrade: &tradeSize, SortOrder: 5,
	}, sc, 1); err != nil {
		t.Fatal(err)
	}
	sizes, err = s.ListReadySizes(ctx, prod.PublicID, sc)
	if err != nil || len(sizes) != 3 || sizes[2].Label != "تجاري" {
		t.Fatalf("sizes sorted = %+v err %v, want sort_order last", sizes, err)
	}
	if got := sizes[2].EffectivePriceLevel(updated, store.PriceLevelTrade); got != tradeSize {
		t.Fatalf("trade ready-size price = %v, want %v", got, tradeSize)
	}
	if err := s.SetReadySizeActive(ctx, sizes[2].PublicID, false, sc, 1); err != nil {
		t.Fatal(err)
	}
	shop, err = s.ListShopProducts(ctx)
	if err != nil || len(shop) != 1 || len(shop[0].Sizes) != 2 {
		t.Fatalf("shop after size off = %+v err %v, want 2 active sizes", shop, err)
	}

	// Delete a ready size; foreign delete reads as not-found.
	if err := s.DeleteReadySize(ctx, size.PublicID, foreign, 1); !errors.Is(err, store.ErrPOSNotFound) {
		t.Fatalf("foreign delete size err = %v, want ErrPOSNotFound", err)
	}
	if err := s.DeleteReadySize(ctx, size.PublicID, sc, 1); err != nil {
		t.Fatal(err)
	}
	sizes, err = s.ListReadySizes(ctx, prod.PublicID, sc)
	if err != nil || len(sizes) != 2 {
		t.Fatalf("sizes after delete = %+v err %v, want 2", sizes, err)
	}
}
