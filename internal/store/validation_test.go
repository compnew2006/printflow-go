package store_test

import (
	"context"
	"errors"
	"testing"

	"printflow-go/internal/money"
	"printflow-go/internal/store"
)

// TestValidationRefusalsAreTyped: every store refusal that a handler
// used to classify by Arabic substring now carries store.ErrValidation
// (errors.Is) with its message byte-identical to before the typed
// migration, so handlers classify by type and users see the same text.
func TestValidationRefusalsAreTyped(t *testing.T) {
	ctx := context.Background()
	sqldb := openTenantDB(t)
	st := newStore(t, sqldb)
	cross := store.BranchScope{CrossBranch: true}
	// One user row for the AssignUserBranch refusals (inserted
	// directly: newStore's zero users limit would refuse CreateUser).
	if _, err := sqldb.Exec(
		`INSERT INTO users (public_id, login, password_hash, name, role, branch_id)
		 VALUES ('typederruser00000000001', 'typed', 'h', 'مستخدم', 'admin', 1)`,
	); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		call func() error
		want string
	}{
		{"activity bad date", func() error {
			_, _, err := st.ListActivity(ctx, cross, store.ActivityFilter{From: "not-a-date"})
			return err
		}, "اكتب التاريخ صح بصيغة سنة-شهر-يوم، زي 2026-12-01"},
		{"activity reversed range", func() error {
			_, _, err := st.ListActivity(ctx, cross, store.ActivityFilter{From: "2026-12-02", To: "2026-12-01"})
			return err
		}, "تاريخ البداية بعد تاريخ النهاية — راجع الفترة"},
		{"asset blank name", func() error {
			_, err := st.AddAsset(ctx, store.FixedAsset{Name: " "})
			return err
		}, "اسم الأصل مطلوب"},
		{"asset negative value", func() error {
			_, err := st.AddAsset(ctx, store.FixedAsset{Name: "ماكينة", Value: money.Piaster(-1)})
			return err
		}, "قيمة الأصل ما ينفعش تكون بالسالب"},
		{"costs bad period", func() error {
			_, _, err := st.ListExternalCosts(ctx, cross, "not-a-date", "2026-12-01")
			return err
		}, "تاريخ البداية مش صح — اكتبه بصيغة سنة-شهر-يوم"},
		{"customer blank name", func() error {
			_, err := st.AddCustomer(ctx, store.Customer{Name: " "})
			return err
		}, "اسم العميل مطلوب"},
		{"supplier blank name", func() error {
			_, err := st.AddSupplier(ctx, store.Supplier{Name: " "})
			return err
		}, "اسم المورد مطلوب"},
		{"user blank login", func() error {
			_, err := st.CreateUser(ctx, store.NewUser{Name: "x", Role: "admin", PasswordHash: "h"})
			return err
		}, "اسم الدخول مطلوب"},
		{"user blank name", func() error {
			_, err := st.CreateUser(ctx, store.NewUser{Login: "x", Role: "admin", PasswordHash: "h"})
			return err
		}, "اسم المستخدم مطلوب"},
		{"user bad role", func() error {
			_, err := st.CreateUser(ctx, store.NewUser{Login: "x", Name: "x", Role: "nope", PasswordHash: "h"})
			return err
		}, "اختار دور صحيح من القايمة"},
		{"user blank password hash", func() error {
			_, err := st.CreateUser(ctx, store.NewUser{Login: "x", Name: "x", Role: "admin"})
			return err
		}, "كلمة المرور المؤقتة مطلوبة"},
		{"user unknown branch", func() error {
			_, err := st.CreateUser(ctx, store.NewUser{Login: "x", Name: "x", Role: "admin", PasswordHash: "h", BranchID: 9999})
			return err
		}, "اختار فرع موجود من القايمة"},
		{"unknown permission key", func() error {
			return st.SetUserPermissions(ctx, 0, 1, "whoever", map[string]bool{"nope.nope": true})
		}, "مفتاح صلاحية غير معروف: nope.nope"},
		{"assign unknown branch", func() error {
			return st.AssignUserBranch(ctx, 0, 1, "typederruser00000000001", 9999, "")
		}, "اختار فرع موجود من القايمة"},
		{"assign unknown employee", func() error {
			return st.AssignUserBranch(ctx, 0, 1, "typederruser00000000001", 1, "no-such-employee")
		}, "الموظف المختار غير موجود — اختار من القايمة"},
		{"counter negative value", func() error {
			_, err := st.RecordCounter(ctx, 1, -1, 0, 0, 1)
			return err
		}, "قراءة العداد ما تنفعش تكون بالسالب"},
		{"counter negative waste", func() error {
			_, err := st.RecordCounter(ctx, 1, 0, -1, 0, 1)
			return err
		}, "الهالك ما ينفعش يكون بالسالب"},
		{"counter unknown machine", func() error {
			_, err := st.RecordCounter(ctx, 9999, 0, 0, 0, 1)
			return err
		}, "الماكينة دي مش موجودة — اختار ماكينة من القايمة"},
		{"employee blank name", func() error {
			_, err := st.AddEmployee(ctx, store.Employee{Name: " "})
			return err
		}, "اسم الموظف مطلوب"},
		{"employee negative salary", func() error {
			_, err := st.AddEmployee(ctx, store.Employee{Name: "x", Salary: money.Piaster(-1)})
			return err
		}, "المرتب ما ينفعش يكون بالسالب"},
		{"employee bad work time", func() error {
			_, err := st.AddEmployee(ctx, store.Employee{Name: "x", WorkStart: "9am"})
			return err
		}, "وقت الشغل لازم يكون بصيغة HH:MM — زي 09:00 و 17:00"},
		{"employee grace out of range", func() error {
			_, err := st.AddEmployee(ctx, store.Employee{Name: "x", GraceMinutes: 121})
			return err
		}, "دقايق السماح لازم تكون من 0 لـ 120 دقيقة"},
		{"quotation negative total", func() error {
			_, err := st.AddQuotation(ctx, store.Quotation{Total: money.Piaster(-1), ValidUntil: "2026-12-31", CustomerName: "x"})
			return err
		}, "إجمالي عرض السعر ما ينفعش يكون بالسالب"},
		{"quotation bad valid-until", func() error {
			_, err := st.AddQuotation(ctx, store.Quotation{ValidUntil: "soon", CustomerName: "x"})
			return err
		}, "تاريخ صلاحية العرض مطلوب ولازم يكون تاريخ صحيح"},
		{"quotation unknown customer", func() error {
			_, err := st.AddQuotation(ctx, store.Quotation{CustomerID: 9999, ValidUntil: "2026-12-31"})
			return err
		}, "العميل ده مش موجود — اختار عميل من القايمة"},
		{"quotation blank customer name", func() error {
			_, err := st.AddQuotation(ctx, store.Quotation{ValidUntil: "2026-12-31"})
			return err
		}, "اسم العميل مطلوب لعرض السعر"},
	}
	for _, tc := range cases {
		err := tc.call()
		if !errors.Is(err, store.ErrValidation) {
			t.Errorf("%s: err = %v, want ErrValidation", tc.name, err)
			continue
		}
		if err.Error() != tc.want {
			t.Errorf("%s: message = %q, want byte-identical %q", tc.name, err.Error(), tc.want)
		}
	}

	// The counter-decrease refusal (formatted message) is typed too.
	machines, err := st.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil || len(machines) == 0 {
		t.Fatalf("Machines: %v (%d)", err, len(machines))
	}
	if _, err := st.RecordCounter(ctx, machines[0].ID, 1000, 0, 0, 1); err != nil {
		t.Fatal(err)
	}
	_, err = st.RecordCounter(ctx, machines[0].ID, 999, 0, 0, 1)
	if !errors.Is(err, store.ErrValidation) {
		t.Errorf("counter decrease: err = %v, want ErrValidation", err)
	}
}
