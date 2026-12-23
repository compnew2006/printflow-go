package handler

import (
	"testing"

	"printflow-go/internal/store"
)

// Arabic count forms on the reports honesty notes: بند/بندان/بنود and
// مصروف/مصروفان/مصروفات, precomputed as labels for the template.
func TestBuildReportsPageCountLabels(t *testing.T) {
	page := buildReportsPage(
		store.MonthlySummary{CostUnknownLines: 4, ExpensesNoWalletCount: 2},
		store.MonthlySummary{}, "", "", store.BranchScope{}, "جنيه",
	)
	if page.CostUnknownLabel != "4 بنود" {
		t.Errorf("CostUnknownLabel = %q, want %q", page.CostUnknownLabel, "4 بنود")
	}
	if page.ExpensesNoWalletLabel != "2 مصروفان" {
		t.Errorf("ExpensesNoWalletLabel = %q, want %q", page.ExpensesNoWalletLabel, "2 مصروفان")
	}
}
