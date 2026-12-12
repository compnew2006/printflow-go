package store_test

import (
	"context"
	"strings"
	"testing"

	"printflow-go/internal/limits"
	"printflow-go/internal/store"
)

func TestMachinesDropdownSeededFour(t *testing.T) {
	ctx := context.Background()
	s := store.NewStore(openTenantDB(t), limits.Limits{MaxBranches: 3})
	machines, err := s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatalf("Machines: %v", err)
	}
	if len(machines) != 4 {
		t.Fatalf("machines = %d, want 4 seeded (dropdown never empty)", len(machines))
	}
	want := []string{"GTO 52", "Kord 64", "SM74", "SM102"}
	for i, name := range want {
		if machines[i].Name != name || machines[i].ID == 0 {
			t.Fatalf("machines[%d] = %+v, want name %q with id", i, machines[i], name)
		}
	}
}

func TestCounterRejectsDecreasingValue(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3})
	machines, err := s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	m := machines[3] // SM102

	if _, err := s.RecordCounter(ctx, m.ID, 1000, 10, 1, 1); err != nil {
		t.Fatalf("RecordCounter 1000: %v", err)
	}
	if _, err := s.RecordCounter(ctx, m.ID, 999, 0, 1, 1); err == nil ||
		!strings.Contains(err.Error(), "العداد") {
		t.Fatalf("decreasing err = %v, want Arabic counter refusal", err)
	}
	var n int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM machine_counters").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want 1 (decreasing stored nothing)", n)
	}
	// Equal value accepted (non-decreasing).
	if _, err := s.RecordCounter(ctx, m.ID, 1000, 0, 1, 1); err != nil {
		t.Fatalf("equal value refused: %v", err)
	}
	// Higher accepted; delta computed in list.
	if _, err := s.RecordCounter(ctx, m.ID, 1750, 25, 1, 1); err != nil {
		t.Fatalf("RecordCounter 1750: %v", err)
	}
	readings, err := s.ListCounters(ctx, store.BranchScope{BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(readings) != 3 || readings[0].Value != 1750 || readings[0].Delta != 750 || !readings[0].HasDelta {
		t.Fatalf("readings = %+v, want newest 1750 delta 750", readings)
	}
	if readings[2].HasDelta {
		t.Fatalf("first reading HasDelta = true, want false: %+v", readings[2])
	}
	if readings[0].MachineName != "SM102" || readings[0].Waste != 25 {
		t.Fatalf("newest = %+v, want SM102 waste 25", readings[0])
	}
	// Latest value surfaces on Machines().
	machines, err = s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !machines[3].HasLatest || machines[3].LatestValue != 1750 {
		t.Fatalf("SM102 latest = %d/%v, want 1750/true", machines[3].LatestValue, machines[3].HasLatest)
	}
}

func TestCounterValidation(t *testing.T) {
	ctx := context.Background()
	tenantDB := openTenantDB(t)
	s := store.NewStore(tenantDB, limits.Limits{MaxBranches: 3})
	machines, err := s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCounter(ctx, machines[0].ID, 100, -1, 1, 1); err == nil ||
		!strings.Contains(err.Error(), "الهالك") {
		t.Fatalf("negative waste err = %v, want Arabic waste refusal", err)
	}
	if _, err := s.RecordCounter(ctx, machines[0].ID, -5, 0, 1, 1); err == nil ||
		!strings.Contains(err.Error(), "العداد") {
		t.Fatalf("negative value err = %v, want Arabic counter refusal", err)
	}
	if _, err := s.RecordCounter(ctx, 99999, 100, 0, 1, 1); err == nil ||
		!strings.Contains(err.Error(), "الماكينة") {
		t.Fatalf("unknown machine err = %v, want Arabic machine refusal", err)
	}
	var n int
	if err := tenantDB.QueryRow("SELECT COUNT(*) FROM machine_counters").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rows = %d, want 0 (refusals stored nothing)", n)
	}
}

func TestListCountersBranchScopeAndMachineFilter(t *testing.T) {
	ctx := context.Background()
	s := store.NewStore(openTenantDB(t), limits.Limits{MaxBranches: 3})
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	machines, err := s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCounter(ctx, machines[0].ID, 500, 0, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordCounter(ctx, machines[1].ID, 700, 0, 1, 2); err != nil {
		t.Fatal(err)
	}
	own, err := s.ListCounters(ctx, store.BranchScope{BranchID: 1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 1 || own[0].BranchID != 1 {
		t.Fatalf("branch1 list = %+v, want only branch 1", own)
	}
	all, err := s.ListCounters(ctx, store.BranchScope{BranchID: 1, CrossBranch: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("cross list = %d, want 2", len(all))
	}
	filtered, err := s.ListCounters(ctx, store.BranchScope{BranchID: 1, CrossBranch: true}, machines[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0].MachineID != machines[1].ID {
		t.Fatalf("machine filter = %+v, want only machine %d", filtered, machines[1].ID)
	}
}

// FIX-COUNTERS-BRANCH (Instinct defect, PR #47): branch 2's Kord 64
// reading 17843 leaked into branch 1 as «آخر قراءة», and branch 1's
// first reading 18000 showed delta 157 computed from branch 2. Table
// rows were branch-filtered; latest summary, delta, and the
// monotonic guard were not. All three are machine+branch scoped;
// branches.cross still sees everything.
func TestCounterBranchIsolation(t *testing.T) {
	ctx := context.Background()
	s := store.NewStore(openTenantDB(t), limits.Limits{MaxBranches: 3})
	if _, err := s.CreateBranch(ctx, "الفرع الثاني"); err != nil {
		t.Fatal(err)
	}
	machines, err := s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	kord := machines[1] // Kord 64
	if kord.Name != "Kord 64" {
		t.Fatalf("machines[1] = %q, want Kord 64", kord.Name)
	}

	// Branch 2 records 17843 on Kord 64.
	if _, err := s.RecordCounter(ctx, kord.ID, 17843, 0, 1, 2); err != nil {
		t.Fatalf("branch2 RecordCounter 17843: %v", err)
	}

	// Branch 1's Machines() latest must not show branch 2's reading.
	machines, err = s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if machines[1].HasLatest {
		t.Fatalf("branch1 Kord latest = %d, want none (branch 2 reading leaked)", machines[1].LatestValue)
	}
	// Cross-branch scope sees it.
	machines, err = s.Machines(ctx, store.BranchScope{BranchID: 1, CrossBranch: true})
	if err != nil {
		t.Fatal(err)
	}
	if !machines[1].HasLatest || machines[1].LatestValue != 17843 {
		t.Fatalf("cross Kord latest = %d/%v, want 17843/true", machines[1].LatestValue, machines[1].HasLatest)
	}

	// Branch 1's first Kord reading: no delta from branch 2's 17843.
	if _, err := s.RecordCounter(ctx, kord.ID, 18000, 0, 1, 1); err != nil {
		t.Fatalf("branch1 RecordCounter 18000: %v", err)
	}
	own, err := s.ListCounters(ctx, store.BranchScope{BranchID: 1}, kord.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 1 || own[0].HasDelta {
		t.Fatalf("branch1 readings = %+v, want one first reading with no delta (not 157)", own)
	}
	// Cross-branch list still computes delta across branches.
	all, err := s.ListCounters(ctx, store.BranchScope{BranchID: 1, CrossBranch: true}, kord.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || !all[0].HasDelta || all[0].Delta != 157 {
		t.Fatalf("cross readings = %+v, want newest delta 157", all)
	}
	// Branch 1 latest now its own 18000.
	machines, err = s.Machines(ctx, store.BranchScope{BranchID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !machines[1].HasLatest || machines[1].LatestValue != 18000 {
		t.Fatalf("branch1 Kord latest = %d/%v, want 18000/true", machines[1].LatestValue, machines[1].HasLatest)
	}

	// Monotonic guard is machine+branch: branch 1 may record below
	// branch 2's value on another machine, and a same-branch decrease
	// refusal names branch 1's own last value, never branch 2's.
	sm74 := machines[2]
	if _, err := s.RecordCounter(ctx, sm74.ID, 5000, 0, 1, 2); err != nil {
		t.Fatalf("branch2 SM74 5000: %v", err)
	}
	if _, err := s.RecordCounter(ctx, sm74.ID, 4000, 0, 1, 1); err != nil {
		t.Fatalf("branch1 SM74 4000 refused by branch 2's 5000: %v", err)
	}
	_, err = s.RecordCounter(ctx, sm74.ID, 3999, 0, 1, 1)
	if err == nil {
		t.Fatal("branch1 SM74 3999 accepted, want same-branch decrease refusal")
	}
	if !strings.Contains(err.Error(), "4000") || strings.Contains(err.Error(), "5000") {
		t.Fatalf("refusal = %q, want it to name branch 1's 4000 and not leak branch 2's 5000", err)
	}
}
