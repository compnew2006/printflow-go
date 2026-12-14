package store_test

import (
	"context"
	"testing"

	"printflow-go/internal/store"
)

// Org settings: empty defaults before first save, persist + reload,
// logo bytes round-trip, overlong fields refused.
func TestOrgSettingsPersistAndLogo(t *testing.T) {
	ctx := context.Background()
	db := openTenantDB(t)
	s := newStore(t, db)

	got, err := s.OrgSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "" || got.HasLogo {
		t.Fatalf("defaults = %+v, want empty", got)
	}
	in := store.OrgSettings{
		Name: "مطبعة الأركان", TaxNumber: "123-456-789",
		Phone: "0223456789", Mobile: "01012345678", Address: "شارع الجمهورية، قنا",
	}
	if err := s.SaveOrgSettings(ctx, in, 1); err != nil {
		t.Fatal(err)
	}
	got, err = s.OrgSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != in.Name || got.TaxNumber != in.TaxNumber || got.Mobile != in.Mobile || got.Address != in.Address {
		t.Fatalf("reloaded = %+v, want %+v", got, in)
	}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}
	if err := s.SaveOrgLogo(ctx, png, "image/png", 1); err != nil {
		t.Fatal(err)
	}
	got, _ = s.OrgSettings(ctx)
	if !got.HasLogo {
		t.Fatal("HasLogo = false after logo save")
	}
	data, ct, err := s.OrgLogo(ctx)
	if err != nil || ct != "image/png" || string(data) != string(png) {
		t.Fatalf("OrgLogo = %v %q %v", data, ct, err)
	}
	// Saving text fields again must not wipe the logo.
	if err := s.SaveOrgSettings(ctx, in, 1); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.OrgSettings(ctx); !got.HasLogo {
		t.Fatal("logo wiped by settings save")
	}
	long := in
	long.Name = string(make([]byte, 201))
	if err := s.SaveOrgSettings(ctx, long, 1); err == nil {
		t.Fatal("overlong name accepted")
	}
}
