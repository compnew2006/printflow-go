package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"printflow-go/internal/limits"
	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

func newStoreAdminStore(t *testing.T) *store.Store {
	t.Helper()
	return store.NewStore(openTenantDB(t), limits.Limits{
		MaxCustomers: 500, MaxInvoicesMonth: 500, MaxWorkOrdersMonth: 500, MaxBranches: 3,
	})
}

// Coupon math is server-side piasters only: percent rounds half-up,
// fixed never exceeds the subtotal, caps/minimum/dates/uses all bind.
func TestCouponDiscountMath(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		coupon   store.StoreCoupon
		subtotal money.Piaster
		want     money.Piaster
		wantErr  bool
	}{
		{"percent half up", store.StoreCoupon{Code: "A", Kind: "percent", Value: 15, Active: true}, 10005, 1501, false}, // 1500.75 -> 1501
		{"percent exact", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: true}, 100000, 10000, false},
		{"percent max cap", store.StoreCoupon{Code: "A", Kind: "percent", Value: 50, MaxDiscount: 20000, Active: true}, 100000, 20000, false},
		{"fixed", store.StoreCoupon{Code: "A", Kind: "fixed", Value: 5000, Active: true}, 100000, 5000, false},
		{"fixed capped at subtotal", store.StoreCoupon{Code: "A", Kind: "fixed", Value: 5000, Active: true}, 3000, 3000, false},
		{"below minimum", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, MinSubtotal: 50000, Active: true}, 49999, 0, true},
		{"at minimum", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, MinSubtotal: 50000, Active: true}, 50000, 5000, false},
		{"inactive", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: false}, 100000, 0, true},
		{"not started", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: true, StartsOn: "2026-12-15"}, 100000, 0, true},
		{"expired", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: true, EndsOn: "2026-12-13"}, 100000, 0, true},
		{"last day ok", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: true, EndsOn: "2026-12-14"}, 100000, 10000, false},
		{"exhausted", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: true, MaxUses: 2, UsedCount: 2}, 100000, 0, true},
		{"percent huge subtotal no overflow", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: true}, 9000000000000005, 900000000000001, false},
		{"zero subtotal", store.StoreCoupon{Code: "A", Kind: "percent", Value: 10, Active: true}, 0, 0, true},
	}
	for _, tc := range cases {
		got, err := store.CouponDiscount(tc.coupon, tc.subtotal, now)
		if tc.wantErr {
			if !errors.Is(err, store.ErrValidation) {
				t.Errorf("%s: err = %v, want validation", tc.name, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: discount = %d err = %v, want %d", tc.name, got, err, tc.want)
		}
	}
}

func TestStoreAdminCRUD(t *testing.T) {
	s := newStoreAdminStore(t)
	ctx := context.Background()

	// Settings singleton: defaults open, then save.
	st, err := s.StoreSettings(ctx)
	if err != nil || !st.Open {
		t.Fatalf("default settings = %+v err %v", st, err)
	}
	if err := s.SaveStoreSettings(ctx, store.StoreSettings{
		Announcement: "خصم الافتتاح", HeroTitle: "اطبع معانا", HeroSubtitle: "جودة وسرعة",
		Open: true, MinOrder: 10000,
	}, 1); err != nil {
		t.Fatal(err)
	}
	st, _ = s.StoreSettings(ctx)
	if st.Announcement != "خصم الافتتاح" || st.MinOrder != 10000 {
		t.Fatalf("saved settings = %+v", st)
	}

	banner, err := s.CreateStoreBanner(ctx, store.StoreBanner{
		Title: "عرض <b>خاص</b>", Subtitle: "لفترة محدودة", ImageURL: "https://example.com/b.png",
		LinkURL: "/shop/legacy#request", SortOrder: 2, Active: true,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateStoreBanner(ctx, store.StoreBanner{
		Title: "x", ImageURL: "javascript:alert(1)", Active: true,
	}, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("javascript image url err = %v", err)
	}
	banner.Title = "عرض محدّث"
	banner.Active = false
	if err := s.UpdateStoreBanner(ctx, banner, 1); err != nil {
		t.Fatal(err)
	}
	banners, err := s.ListStoreBanners(ctx, false)
	if err != nil || len(banners) != 1 || banners[0].Title != "عرض محدّث" {
		t.Fatalf("banners = %+v err %v", banners, err)
	}
	if pub, _ := s.ListStoreBanners(ctx, true); len(pub) != 0 {
		t.Fatalf("inactive banner public: %+v", pub)
	}
	if err := s.DeleteStoreBanner(ctx, banner.PublicID, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteStoreBanner(ctx, banner.PublicID, 1); !errors.Is(err, store.ErrStoreAdminNotFound) {
		t.Fatalf("double delete err = %v", err)
	}

	work, err := s.CreateStoreWork(ctx, store.StoreWork{
		Title: "فلاير محل", Category: "فلاير / بروشور", Description: "شغلنا", Active: true,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	work.Category = "كروت شخصية"
	if err := s.UpdateStoreWork(ctx, work, 1); err != nil {
		t.Fatal(err)
	}
	if works, _ := s.ListStoreWorks(ctx, true); len(works) != 1 || works[0].Category != "كروت شخصية" {
		t.Fatalf("works = %+v", works)
	}
	if err := s.DeleteStoreWork(ctx, work.PublicID, 1); err != nil {
		t.Fatal(err)
	}

	faq, err := s.CreateStoreFAQ(ctx, store.StoreFAQ{Question: "التسليم امتى؟", Answer: "يومين", Active: true}, 1)
	if err != nil {
		t.Fatal(err)
	}
	faq.Answer = "ثلاثة أيام"
	if err := s.UpdateStoreFAQ(ctx, faq, 1); err != nil {
		t.Fatal(err)
	}
	if faqs, _ := s.ListStoreFAQs(ctx, true); len(faqs) != 1 || faqs[0].Answer != "ثلاثة أيام" {
		t.Fatalf("faqs = %+v", faqs)
	}
	if err := s.DeleteStoreFAQ(ctx, faq.PublicID, 1); err != nil {
		t.Fatal(err)
	}

	zone, err := s.CreateStoreDeliveryZone(ctx, store.StoreDeliveryZone{
		Name: "وسط البلد", Fee: 4000, ETAText: "نفس اليوم", Active: true,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	zone.Fee = 4500
	if err := s.UpdateStoreDeliveryZone(ctx, zone, 1); err != nil {
		t.Fatal(err)
	}
	if zones, _ := s.ListStoreDeliveryZones(ctx, true); len(zones) != 1 || zones[0].Fee != 4500 {
		t.Fatalf("zones = %+v", zones)
	}
	if err := s.DeleteStoreDeliveryZone(ctx, zone.PublicID, 1); err != nil {
		t.Fatal(err)
	}

	coupon, err := s.CreateStoreCoupon(ctx, store.StoreCoupon{
		Code: " welcome10 ", Kind: "percent", Value: 10, Active: true,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if coupon.Code != "WELCOME10" {
		t.Fatalf("coupon code not normalised: %q", coupon.Code)
	}
	if _, err := s.CreateStoreCoupon(ctx, store.StoreCoupon{
		Code: "WELCOME10", Kind: "fixed", Value: 100, Active: true,
	}, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("duplicate coupon err = %v", err)
	}
	if _, err := s.CreateStoreCoupon(ctx, store.StoreCoupon{
		Code: "BAD", Kind: "percent", Value: 101, Active: true,
	}, 1); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("percent>100 err = %v", err)
	}
	coupon.Value = 20
	if err := s.UpdateStoreCoupon(ctx, coupon, 1); err != nil {
		t.Fatal(err)
	}
	if coupons, _ := s.ListStoreCoupons(ctx); len(coupons) != 1 || coupons[0].Value != 20 {
		t.Fatalf("coupons = %+v", coupons)
	}
	if err := s.DeleteStoreCoupon(ctx, coupon.PublicID, 1); err != nil {
		t.Fatal(err)
	}
}

// Cart + coupon + delivery snapshot on the request, applied
// server-side when staff price it: staff net 1000.00, coupon 10% of
// the 800.00 cart subtotal = 80.00 off, delivery 40.00 on, so the
// priced net is 960.00 and the VAT-inclusive quote is 1094.40.
func TestStorefrontCartCouponDeliveryPricing(t *testing.T) {
	s := newStoreAdminStore(t)
	ctx := context.Background()
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "كارت شخصي", Kind: store.POSProductUnit, Price: 40000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateStoreCoupon(ctx, store.StoreCoupon{
		Code: "SAVE10", Kind: "percent", Value: 10, MaxUses: 1, Active: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	zone, err := s.CreateStoreDeliveryZone(ctx, store.StoreDeliveryZone{
		Name: "وسط البلد", Fee: 4000, Active: true,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}

	in := store.StorefrontInput{
		Name: "سارة العميلة", Phone: "01012345678", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[1], Description: "كروت من السلة",
		Qty: 2, NeededBy: "2099-01-10",
		CartItems:            []store.CartItemInput{{ProductPublicID: product.PublicID, Qty: 2}},
		CouponCode:           "save10",
		DeliveryZonePublicID: zone.PublicID,
	}
	req, _, _, err := s.CreateStorefrontRequest(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if req.CartSubtotal != 80000 || req.CouponCode != "SAVE10" || req.CouponDiscount != 8000 ||
		req.DeliveryFee != 4000 || req.DeliveryZoneName != "وسط البلد" || len(req.CartItems) != 1 {
		t.Fatalf("request snapshot = %+v", req)
	}
	// Coupon use is consumed at submit: a second submit is refused.
	in.Phone = "01012345679"
	if _, _, _, err := s.CreateStorefrontRequest(ctx, in); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("exhausted coupon err = %v", err)
	}
	// Unknown product / zone are validation, never a silent zero.
	in.CouponCode = ""
	in.CartItems = []store.CartItemInput{{ProductPublicID: "nope", Qty: 1}}
	if _, _, _, err := s.CreateStorefrontRequest(ctx, in); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("unknown product err = %v", err)
	}

	priced, err := s.PriceStorefrontRequest(ctx, req.PublicID,
		store.BranchScope{BranchID: 1}, 1, 1, money.Piaster(100000), "2099-01-01")
	if err != nil {
		t.Fatal(err)
	}
	if priced.QuotationTotal != 109440 {
		t.Fatalf("quotation total = %d, want 109440 (960.00 net + 14%% VAT)", priced.QuotationTotal)
	}
}

// Rejecting a request releases its coupon use.
func TestStorefrontRejectReleasesCoupon(t *testing.T) {
	s := newStoreAdminStore(t)
	ctx := context.Background()
	product, err := s.CreatePOSProduct(ctx, store.POSProduct{
		Name: "استيكر", Kind: store.POSProductUnit, Price: 10000, BranchID: 1,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateStoreCoupon(ctx, store.StoreCoupon{
		Code: "ONCE", Kind: "fixed", Value: 1000, MaxUses: 1, Active: true,
	}, 1); err != nil {
		t.Fatal(err)
	}
	in := store.StorefrontInput{
		Name: "سارة", Phone: "01012345678", BranchID: 1,
		WorkType: store.StorefrontWorkTypes[3], Description: "استيكر",
		Qty: 1, NeededBy: "2099-01-10",
		CartItems:  []store.CartItemInput{{ProductPublicID: product.PublicID, Qty: 1}},
		CouponCode: "ONCE",
	}
	req, _, _, err := s.CreateStorefrontRequest(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RejectStorefrontRequest(ctx, req.PublicID, store.BranchScope{BranchID: 1}, 1); err != nil {
		t.Fatal(err)
	}
	coupons, _ := s.ListStoreCoupons(ctx)
	if len(coupons) != 1 || coupons[0].UsedCount != 0 {
		t.Fatalf("coupon after reject = %+v", coupons)
	}
	// And the code works again for the next customer.
	in.Phone = "01012345679"
	if _, _, _, err := s.CreateStorefrontRequest(ctx, in); err != nil {
		t.Fatalf("coupon reuse after reject: %v", err)
	}
}
