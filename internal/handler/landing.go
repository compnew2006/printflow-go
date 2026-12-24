package handler

import (
	"html/template"
	"net/http"

	"printflow-go/internal/templates"
)

// PricingPlan is one published subscription tier. This catalog is the
// single source for the prices and limits shown on the public landing
// page; migration 003_pricing_plans.sql seeds the same limits as real
// system plans (basic/pro/business) so the super-admin can assign
// them when creating a tenant, and landing_test.go pins the two
// against each other so they cannot drift apart.
//
// Prices were approved by the owner on 2026-12-24 as trial prices
// (499/999/1,999 EGP per month; annual = 10 months). AnnualEGP is
// derived, never stored separately.
type PricingPlan struct {
	ID            string // system plans.name
	Name          string // Arabic display name
	MonthlyEGP    int
	Featured      bool
	Users         int
	Customers     int
	OrdersMonth   int
	InvoicesMonth int
	Branches      int
	Employees     int
	StorageBytes  int64
	FileBytes     int64
	StorageLabel  string
	FileLabel     string
	Blurb         string
}

// AnnualEGP is the annual price: ten monthly payments.
func (p PricingPlan) AnnualEGP() int { return p.MonthlyEGP * 10 }

// MonthlyLabel/AnnualLabel are the prices with thousands separators
// for display (1,999 not 1999).
func (p PricingPlan) MonthlyLabel() string { return formatEGP(p.MonthlyEGP) }
func (p PricingPlan) AnnualLabel() string  { return formatEGP(p.AnnualEGP()) }

func formatEGP(n int) string {
	s := itoa(n)
	if len(s) <= 3 {
		return s
	}
	return s[:len(s)-3] + "," + s[len(s)-3:]
}

const (
	gb = 1024 * 1024 * 1024
	mb = 1024 * 1024
)

// PricingPlans is the published catalog, cheapest first. The pro tier
// carries exactly the limits of the seeded 'default' plan; basic and
// business scale around it.
var PricingPlans = []PricingPlan{
	{
		ID: "basic", Name: "الأساسية", MonthlyEGP: 499,
		Users: 2, Customers: 200, OrdersMonth: 100, InvoicesMonth: 100,
		Branches: 1, Employees: 5, StorageBytes: 256 * mb, FileBytes: 10 * mb,
		StorageLabel: "256 ميجا تخزين", FileLabel: "ملف لحد 10 ميجا",
		Blurb: "لمطبعة صغيرة بفرع واحد وفريق صغير.",
	},
	{
		ID: "pro", Name: "الاحترافية", MonthlyEGP: 999, Featured: true,
		Users: 5, Customers: 500, OrdersMonth: 500, InvoicesMonth: 500,
		Branches: 3, Employees: 10, StorageBytes: 1 * gb, FileBytes: 20 * mb,
		StorageLabel: "1 جيجا تخزين", FileLabel: "ملف لحد 20 ميجا",
		Blurb: "للمطبعة اللي شغلها اليومي كله على النظام.",
	},
	{
		ID: "business", Name: "الأعمال", MonthlyEGP: 1999,
		Users: 15, Customers: 2000, OrdersMonth: 2000, InvoicesMonth: 2000,
		Branches: 10, Employees: 50, StorageBytes: 5 * gb, FileBytes: 50 * mb,
		StorageLabel: "5 جيجا تخزين", FileLabel: "ملف لحد 50 ميجا",
		Blurb: "لفروع كتير وفريق أكبر وحجم شغل أعلى.",
	},
}

// trialDays is the free-trial length shown on the landing page.
const trialDays = 14

var landingTemplate = template.Must(template.New("landing").Parse(templates.LandingHTML))

// renderLanding serves the public marketing page. It reads no tenant
// data and sets no cookie: an anonymous visit must never rotate the
// login CSRF token (the favicon P0 lesson in auth.go).
func renderLanding(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = landingTemplate.Execute(w, struct {
		Plans     []PricingPlan
		TrialDays int
	}{Plans: PricingPlans, TrialDays: trialDays})
}

// Pricing redirects /pricing to the pricing section of the landing
// page, so the prices live in exactly one place.
func (s *Server) Pricing(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/#pricing", http.StatusFound)
}
