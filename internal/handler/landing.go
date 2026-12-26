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
	// Group from the right in threes at every magnitude
	// (1,000,000, not 1000,000).
	var b []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			b = append(b, ',')
		}
		b = append(b, c)
	}
	return string(b)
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
		StorageLabel: "1 جيجا تخزين", FileLabel: "ملف لحد 10 ميجا",
		Blurb: "للمطبعة اللي شغلها اليومي كله على النظام.",
	},
	{
		ID: "business", Name: "الأعمال", MonthlyEGP: 1999,
		Users: 15, Customers: 2000, OrdersMonth: 2000, InvoicesMonth: 2000,
		Branches: 10, Employees: 50, StorageBytes: 5 * gb, FileBytes: 50 * mb,
		StorageLabel: "5 جيجا تخزين", FileLabel: "ملف لحد 10 ميجا",
		Blurb: "لفروع كتير وفريق أكبر وحجم شغل أعلى.",
	},
}

// FileLabel advertises the effective upload cap: every upload path
// caps a file at min(10MB, plan limit) today (uploads.go), so the
// label says 10MB on every tier even though pro/business plan rows
// allow more — advertising 20/50MB would sell a difference that
// does not exist yet.

// trialDays is the free-trial length shown on the landing page.
const trialDays = 14

var landingTemplate = template.Must(template.New("landing").Parse(templates.LandingHTML))

// renderLanding serves the public marketing page. It reads no tenant
// data and sets no cookie: an anonymous visit must never rotate the
// login CSRF token (the favicon P0 lesson in auth.go).
func renderLanding(w http.ResponseWriter) { renderLandingFocus(w, false) }

func renderLandingFocus(w http.ResponseWriter, pricingFocus bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = landingTemplate.Execute(w, struct {
		Plans        []PricingPlan
		TrialDays    int
		PricingFocus bool
	}{Plans: PricingPlans, TrialDays: trialDays, PricingFocus: pricingFocus})
}

// Pricing serves /pricing: an anonymous visitor redirects to the
// pricing section of the landing page (prices live in one place);
// a signed-in user would land on the dashboard there, so they get
// the landing page itself with the pricing section focused.
func (s *Server) Pricing(w http.ResponseWriter, r *http.Request) {
	// Same URL redirects or serves the page depending on the
	// session cookie (like Home): never let a cache replay one
	// variant for the other.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
	user, err := s.resolveUser(r)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if user == nil {
		http.Redirect(w, r, "/#pricing", http.StatusFound)
		return
	}
	renderLandingFocus(w, true)
}
