// Command server is the PrintFlow Go server entrypoint.
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"printflow-go/internal/config"
	"printflow-go/internal/db"
	"printflow-go/internal/handler"
	"printflow-go/internal/middleware"
	"printflow-go/internal/notify"
	"printflow-go/internal/seed"
	"printflow-go/internal/tenant"
	"printflow-go/static"
)

func main() {
	// -seed (Task 9): seed the first per-tenant admin from the
	// PF_TENANT_SLUG / PF_ADMIN_LOGIN / PF_ADMIN_PASSWORD env vars,
	// then exit without serving. It runs before config.Load so
	// seeding needs only those three vars (plus DATA_DIR, same
	// default as the server) — no SESSION_SECRET, no port, and no
	// super-admin bootstrap side effect.
	seedFlag := flag.Bool("seed", false, "seed the first per-tenant admin from PF_TENANT_SLUG, PF_ADMIN_LOGIN and PF_ADMIN_PASSWORD, then exit")
	seedDemoFlag := flag.Bool("seed-demo", false, "seed demo data matching the audit figures into the empty tenant named by PF_TENANT_SLUG, then exit")
	flag.Parse()
	if *seedFlag && *seedDemoFlag {
		fmt.Fprintln(os.Stderr, "seed: -seed and -seed-demo are mutually exclusive; run them one at a time")
		os.Exit(1)
	}
	if *seedFlag {
		if err := runSeed(); err != nil {
			fmt.Fprintf(os.Stderr, "seed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if *seedDemoFlag {
		if err := runSeedDemo(); err != nil {
			fmt.Fprintf(os.Stderr, "seed-demo: %v\n", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "data dir: %v\n", err)
		os.Exit(1)
	}
	systemDB, err := db.OpenSystem(filepath.Join(cfg.DataDir, "system.db"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "system db: %v\n", err)
		os.Exit(1)
	}
	defer systemDB.Close()

	// First super-admin bootstrap: on an empty system DB,
	// PRINTFLOW_ADMIN_PASSWORD creates login "admin" with a forced
	// password change. Double-click runs without env vars get a
	// generated password, shown once in this console window and
	// saved in DATA_DIR/first-login.txt (0600), deleted immediately
	// when the password is changed (startup cleanup is a backstop). Once any
	// super-admin exists the env password is ignored (never a reset).
	firstLoginPath := filepath.Join(cfg.DataDir, "first-login.txt")
	cleanupFirstLogin(systemDB, firstLoginPath)
	adminPassword := os.Getenv("PRINTFLOW_ADMIN_PASSWORD")
	generated := ""
	if adminPassword == "" {
		var superAdmins int
		if err := systemDB.QueryRow("SELECT COUNT(*) FROM super_admins").Scan(&superAdmins); err != nil {
			fmt.Fprintf(os.Stderr, "bootstrap super-admin: check existing super-admins: %v\n", err)
			os.Exit(1)
		}
		if superAdmins == 0 {
			pw, err := generateFirstPassword()
			if err != nil {
				fmt.Fprintf(os.Stderr, "generate first password: %v\n", err)
				os.Exit(1)
			}
			adminPassword, generated = pw, pw
		}
	}
	// Write first-login.txt BEFORE creating the admin: if the write
	// fails, no account exists yet and the next start retries,
	// instead of a permanent lockout with an unknown password.
	if generated != "" {
		if err := writeFirstLogin(firstLoginPath, generated); err != nil {
			fmt.Fprintf(os.Stderr, "write first-login.txt: %v\n", err)
			os.Exit(1)
		}
	}
	created, err := seed.BootstrapSuperAdmin(systemDB, adminPassword)
	if err != nil {
		if generated != "" {
			_ = os.Remove(firstLoginPath)
		}
		fmt.Fprintf(os.Stderr, "bootstrap super-admin: %v\n", err)
		os.Exit(1)
	}
	if created && generated != "" {
		printFirstLogin(os.Stdout, isInteractive(), generated, firstLoginPath)
	} else if created {
		fmt.Println("created first super-admin \"admin\" from PRINTFLOW_ADMIN_PASSWORD; password change forced at first login")
	} else if _, err := os.Stat(firstLoginPath); err == nil {
		fmt.Printf("First-login details are in %s (delete it after changing the password)\n", firstLoginPath)
	}

	reg := tenant.NewRegistry(systemDB, cfg.DataDir)
	srv := handler.NewWithRegistry(reg)
	srv.FirstLoginPath = firstLoginPath
	// Customer WhatsApp notifications (Task F3) via the owner's
	// existing Gowa gateway, configured by environment only
	// (PRINTFLOW_WHATSAPP_GATEWAY_URL + username/password/device).
	// Unset = disabled no-op; malformed = refuse to start rather
	// than silently drop customer messages. Credentials are never
	// logged.
	notifier, err := notify.FromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "whatsapp notifications: %v\n", err)
		os.Exit(1)
	}
	srv.Notifier = notifier
	if notify.Enabled(notifier) {
		fmt.Println("whatsapp notifications enabled via PRINTFLOW_WHATSAPP_GATEWAY_URL")
	}

	mux := http.NewServeMux()
	// Home matches ONLY "/" (Go 1.22+ exact-match pattern): the plain
	// "/" pattern is a catch-all, so unmatched paths (including the
	// browser's automatic /favicon.ico) would land on Home and its
	// redirect to /login — rotating the login CSRF token and breaking
	// a form already open in the browser (Instinct finding 2 [P0]).
	mux.HandleFunc("GET /{$}", srv.Home)
	mux.HandleFunc("GET /pricing", srv.Pricing)
	mux.HandleFunc("GET /search", srv.GlobalSearch)
	// The one hand-written stylesheet, embedded (Task 9). Public:
	// the login page needs it before any session exists. No external
	// fonts or assets, so CSP default-src 'self' is satisfied.
	mux.HandleFunc("GET /static/style.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write([]byte(static.StyleCSS))
	})
	// The live order-status client (Task L2), embedded and served
	// like the stylesheet: same-origin, so CSP default-src 'self'
	// allows it and the tracking page needs no inline script.
	mux.HandleFunc("GET /static/live.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(static.LiveJS))
	})
	// Production kanban drag client, embedded like live.js.
	mux.HandleFunc("GET /static/kanban.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(static.KanbanJS))
	})
	// The POS cashier client, embedded and served like live.js:
	// same-origin, so CSP default-src 'self' allows it.
	mux.HandleFunc("GET /static/pos.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(static.PosJS))
	})
	// The work-order pricing client (Enter guard on line forms),
	// embedded and served like live.js: same-origin, so CSP
	// default-src 'self' allows it.
	mux.HandleFunc("GET /static/workorder.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(static.WorkorderJS))
	})
	// The Arabic validation client, embedded and served like
	// live.js: same-origin, so CSP default-src 'self' allows it.
	mux.HandleFunc("GET /static/validate.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(static.ValidateJS))
	})
	mux.HandleFunc("GET /favicon.ico", handler.Favicon)
	// robots.txt (Task 38): default deny-all; PRINTFLOW_ROBOTS_ALLOW
	// opens crawling for a public marketing site only.
	mux.Handle("GET /robots.txt", middleware.Robots(cfg.RobotsAllow))
	mux.HandleFunc("/login", srv.Login)
	mux.HandleFunc("/logout", srv.Logout)
	mux.HandleFunc("/change-password", srv.ChangePassword)
	// Tracking (Task 26): the dashboard tile target — role views over
	// real orders, the MT8 stage-transition endpoint live, and stage
	// settings (management/admin only, enforced in the handler).
	mux.HandleFunc("GET /work-orders", srv.TrackingList)
	mux.HandleFunc("POST /work-orders/{publicID}/stage", srv.WorkOrderStageTransition)
	mux.HandleFunc("POST /stages/{stageID}", srv.StageSettingsUpdate)
	mux.HandleFunc("GET /work-orders/new", srv.WorkOrderNew)
	mux.HandleFunc("POST /work-orders/new/lines", srv.WorkOrderAddLine)
	mux.HandleFunc("POST /work-orders/new/lines/{lineID}/delete", srv.WorkOrderDeleteLine)
	mux.HandleFunc("POST /work-orders/new/discount", srv.WorkOrderSetDiscount)
	mux.HandleFunc("POST /work-orders/new/customer", srv.WorkOrderSetCustomer)
	mux.HandleFunc("GET /invoices", srv.InvoicesList)
	mux.HandleFunc("GET /invoices/{publicID}", srv.InvoiceView)
	mux.HandleFunc("GET /invoices/{publicID}/print", srv.InvoicePrintView)
	mux.HandleFunc("POST /invoices/{publicID}/discount", srv.InvoiceSetDiscount)
	mux.HandleFunc("POST /invoices/{publicID}/customer", srv.InvoiceSetCustomer)
	mux.HandleFunc("POST /invoices/{publicID}/finalise", srv.InvoiceFinalise)
	mux.HandleFunc("POST /invoices/{publicID}/payments", srv.InvoicePaymentCreate)
	// Customers (Task 23): list/search/create, IDOR-safe profile by
	// public ID, guarded delete. Permission gates inside the handlers
	// (Task 32: customers.view/create, delete has its own key).
	mux.HandleFunc("GET /customers", srv.CustomersList)
	mux.HandleFunc("POST /customers", srv.CustomerCreate)
	mux.HandleFunc("GET /customers/{publicID}", srv.CustomerProfile)
	mux.HandleFunc("POST /customers/{publicID}/delete", srv.CustomerDelete)
	mux.HandleFunc("POST /customers/{publicID}/price-level", srv.CustomerPriceLevelUpdate)
	mux.HandleFunc("POST /customers/{publicID}/edit", srv.CustomerEdit)
	mux.HandleFunc("POST /customers/{publicID}/merge", srv.CustomerMerge)
	mux.HandleFunc("POST /customers/{publicID}/allocate-payment", srv.CustomerAllocatePayment)
	// Customer portal (Stage 10, Task F1): management issue/revoke
	// (auth + CSRF + customers.portal + branch scope inside the
	// handlers) and the no-login customer surface. The portal GETs
	// read no session; every dead/foreign token is one generic 404.
	mux.HandleFunc("POST /customers/{publicID}/portal-token", srv.PortalTokenIssue)
	mux.HandleFunc("POST /customers/{publicID}/portal-token/{tokenPublicID}/revoke", srv.PortalTokenRevoke)
	mux.HandleFunc("GET /p/{token}", srv.PortalPage)
	mux.HandleFunc("GET /p/{token}/invoices/{publicID}", srv.PortalInvoicePage)
	// Live portal status (Stage 10, Task F10): the token-scoped
	// status fragment the portal's live.js client re-reads on each
	// SSE event / 15s poll; the stream itself is GET /events with a
	// portal_token param (below). Own order only, generic 404 else.
	mux.HandleFunc("GET /p/{token}/orders/{publicID}/status-fragment", srv.PortalOrderStatusFragment)
	// Proof approval (Stage 10, Task F2): customer decide/download
	// through the portal token (own only, generic 404 foreign,
	// double-submit CSRF), management/designer versions page +
	// upload + download (designer.view + CSRF + branch scope), and
	// the work ticket, hard-blocked without an approved proof.
	mux.HandleFunc("GET /p/{token}/proofs/{publicID}", srv.PortalProofDownload)
	// Storefront + custom request (EgyPrint item 2): public tenant
	// shop page + no-account request form (slug-scoped, CSRF
	// double-submit, honeypot, rate limits, Task 35 upload pipeline
	// inside the handlers), the request-scoped page a submit issues
	// (/r/{token}: this request's quote/proof only, never the
	// portal), the staff inbox (storefront.view/manage + CSRF +
	// branch scope), and the customer's price approval in the real
	// portal. No online payment: pay at shop / bank transfer,
	// recorded via invoice payments.
	mux.HandleFunc("GET /shop/{slug}", srv.ShopPage)
	mux.HandleFunc("POST /shop/{slug}/request", srv.ShopRequestCreate)
	mux.HandleFunc("GET /r/{token}", srv.StorefrontRequestPage)
	mux.HandleFunc("POST /r/{token}/approve-price", srv.StorefrontScopedApprovePrice)
	mux.HandleFunc("GET /r/{token}/proofs/{publicID}", srv.StorefrontScopedProofDownload)
	mux.HandleFunc("POST /r/{token}/proofs/{publicID}/decide", srv.StorefrontScopedProofDecide)
	mux.HandleFunc("GET /storefront-requests", srv.StorefrontInbox)
	mux.HandleFunc("POST /storefront-requests/{publicID}/price", srv.StorefrontPrice)
	mux.HandleFunc("POST /storefront-requests/{publicID}/reject", srv.StorefrontReject)
	mux.HandleFunc("POST /storefront-requests/{publicID}/convert", srv.StorefrontConvert)
	mux.HandleFunc("GET /storefront-requests/{publicID}/file", srv.StorefrontFileDownload)
	mux.HandleFunc("POST /p/{token}/storefront/{publicID}/approve-price", srv.PortalStorefrontApprovePrice)
	mux.HandleFunc("POST /shop/{slug}/cart/add", srv.ShopCartAdd)
	mux.HandleFunc("POST /shop/{slug}/cart/clear", srv.ShopCartClear)
	mux.HandleFunc("GET /store-admin", srv.StoreAdminPage)
	mux.HandleFunc("POST /store-admin/settings", srv.StoreAdminSettingsSave)
	mux.HandleFunc("POST /store-admin/{kind}", srv.StoreAdminCreate)
	mux.HandleFunc("POST /store-admin/{kind}/{publicID}/edit", srv.StoreAdminUpdate)
	mux.HandleFunc("POST /store-admin/{kind}/{publicID}/delete", srv.StoreAdminDelete)
	mux.HandleFunc("POST /store-admin/products/{publicID}/category", srv.StoreAdminProductCategory)
	mux.HandleFunc("POST /p/{token}/proofs/{publicID}/decide", srv.PortalProofDecide)
	mux.HandleFunc("GET /work-orders/{publicID}/proofs", srv.ProofsPage)
	// Shipments (Stage 10, Task F8): management parcels per work
	// order — add + auditable status/tracking corrections
	// (shipments.view/manage + CSRF + branch scope inside the
	// handlers). A shipment change never moves the job stage and
	// never sends a message on its own.
	mux.HandleFunc("GET /work-orders/{publicID}/shipments", srv.ShipmentsPage)
	mux.HandleFunc("POST /work-orders/{publicID}/shipments", srv.ShipmentCreate)
	mux.HandleFunc("POST /work-orders/{publicID}/shipments/{shipmentPublicID}/correct", srv.ShipmentCorrect)
	// Barcode/QR job tracking (Stage 10, Task F9): the workshop
	// floor scan (workshop.scan + CSRF + branch scope inside the
	// handlers; foreign job code = generic 404). A scan records a
	// server-timestamped measurement only — it never moves the
	// stage, sends a message, or changes a price.
	// POS cashier (EgyPrint item 1): terminals, shifts with float +
	// close reconciliation, product grid over the catalog + POS
	// products, custom/area lines, fee-bearing payment methods and
	// refunds — all on the existing invoice/payment/treasury flow
	// (pos.* permission gates + CSRF inside the handlers).
	mux.HandleFunc("GET /pos", srv.POSPage)
	mux.HandleFunc("GET /pos/reports", srv.POSReportsPage)
	mux.HandleFunc("GET /pos/shifts/{shiftID}", srv.POSShiftDetail)
	mux.HandleFunc("POST /pos/terminals", srv.POSTerminalCreate)
	mux.HandleFunc("POST /pos/methods", srv.POSMethodCreate)
	mux.HandleFunc("POST /pos/methods/{methodID}/wallet", srv.POSMethodWallet)
	mux.HandleFunc("POST /pos/products", srv.POSProductCreate)
	mux.HandleFunc("POST /pos/bom", srv.POSBOMCreate)
	mux.HandleFunc("POST /pos/bom/{bomID}/delete", srv.POSBOMDelete)
	mux.HandleFunc("POST /pos/bom/{bomID}/edit", srv.POSBOMUpdate)
	mux.HandleFunc("POST /pos/bom/{bomID}/toggle", srv.POSBOMToggle)
	mux.HandleFunc("POST /pos/shifts/open", srv.POSShiftOpen)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/lines", srv.POSLineAdd)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/customer", srv.POSCartCustomerSet)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/clear", srv.POSCartClear)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/checkout", srv.POSCheckout)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/refund", srv.POSRefund)
	mux.HandleFunc("POST /pos/shifts/{shiftID}/close", srv.POSShiftClose)
	mux.HandleFunc("GET /scan", srv.ScanPage)
	mux.HandleFunc("POST /scan", srv.ScanCreate)
	mux.HandleFunc("POST /work-orders/{publicID}/proofs", srv.ProofUpload)
	mux.HandleFunc("GET /proofs/{publicID}", srv.ProofDownload)
	mux.HandleFunc("GET /work-orders/{publicID}/ticket", srv.WorkTicketPage)
	// Suppliers + expenses (Task 24): list/create. An expense may be
	// paid from a treasury wallet (Task 25 picker + balance check).
	mux.HandleFunc("GET /suppliers", srv.SuppliersList)
	mux.HandleFunc("POST /suppliers", srv.SupplierCreate)
	// Supplier payments + adjustment notes (EgyPrint gap audit,
	// migration 053): suppliers.create inside the handlers; paying
	// from a wallet also requires treasury.movement.create.
	mux.HandleFunc("POST /suppliers/{publicID}/payment", srv.SupplierPaymentCreate)
	mux.HandleFunc("POST /suppliers/{publicID}/adjustment", srv.SupplierAdjustmentCreate)
	// Purchase orders (Stage 10, Task F5): management list/create/
	// detail/partial-receive, branch-scoped unless branches.cross
	// (purchase_orders.* + CSRF inside the handlers).
	mux.HandleFunc("GET /purchase-orders", srv.PurchaseOrdersList)
	mux.HandleFunc("POST /purchase-orders", srv.PurchaseOrderCreate)
	mux.HandleFunc("GET /purchase-orders/{publicID}", srv.PurchaseOrderView)
	mux.HandleFunc("POST /purchase-orders/{publicID}/receive", srv.PurchaseOrderReceive)
	mux.HandleFunc("GET /expenses", srv.ExpensesList)
	mux.HandleFunc("POST /expenses", srv.ExpenseCreate)
	mux.HandleFunc("POST /expenses/categories", srv.ExpenseCategoryCreate)
	// Treasury (Task 25): wallets with computed balances + movements,
	// branch-scoped unless branches.cross.
	mux.HandleFunc("GET /treasury", srv.TreasuryList)
	mux.HandleFunc("POST /treasury/wallets", srv.TreasuryWalletCreate)
	mux.HandleFunc("POST /treasury/movements", srv.TreasuryMovementCreate)
	mux.HandleFunc("POST /treasury/transfer", srv.TreasuryTransferCreate)
	// Employees + payroll settings (Task 27): branch-scoped list/create
	// plus the attendance-import stub (validates extension/size, stores
	// nothing — Stage 8 parses for real).
	mux.HandleFunc("GET /employees", srv.EmployeesList)
	mux.HandleFunc("POST /employees", srv.EmployeeCreate)
	mux.HandleFunc("POST /employees/attendance", srv.AttendanceImportStub)
	// Machine counters (Task 28): dropdown from the catalog machines
	// (audit B4 — never empty), monotonic readings, branch-scoped list.
	mux.HandleFunc("GET /counters", srv.CountersList)
	mux.HandleFunc("POST /counters", srv.CounterCreate)
	// Quotations (Task 29): computed status (expiry never stored),
	// open count/total exclude expired (audit B7), branch-scoped;
	// delete is management/admin + confirm + CSRF.
	mux.HandleFunc("GET /quotations", srv.QuotationsList)
	mux.HandleFunc("POST /quotations", srv.QuotationCreate)
	mux.HandleFunc("POST /quotations/{publicID}/convert", srv.QuotationConvert)
	mux.HandleFunc("POST /quotations/{publicID}/delete", srv.QuotationDelete)
	// Follow-ups (Stage 10, Task F3): management chase list — quiet
	// quotes + unchased overdue invoices ranked by value — and the
	// WhatsApp reminder action (followups.view + branch scope +
	// CSRF inside the handlers).
	mux.HandleFunc("GET /follow-ups", srv.FollowUpsPage)
	mux.HandleFunc("POST /follow-ups/chase", srv.FollowUpChase)
	// Reports (Task 30): equal-days comparison (B6), named
	// collections components (B8), wallet reconciliation.
	// CanSeePricing gate inside the handler (workshop/designer 403).
	mux.HandleFunc("GET /reports", srv.ReportsPage)
	// CSV export (Task 36): same summary + gates as the page, plus
	// the reports.export switch enforced inside the handler.
	mux.HandleFunc("GET /reports/export.csv", srv.ReportsExportCSV)
	// VAT report (Stage 10, Task F7): output VAT per finalised
	// invoice minus recorded input VAT on expenses, equal-length
	// comparison; page gates = reports gates, CSV adds
	// reports.export (inside the handlers).
	mux.HandleFunc("GET /reports/vat", srv.VATReportPage)
	mux.HandleFunc("GET /reports/vat.csv", srv.VATReportCSV)
	// Operational reports (reports index on GET /reports, grouped
	// sales/customers/inventory/finance/production): one uniform
	// page + CSV per slug, same gates as /reports, CSV adds
	// reports.export. Literal /reports/vat and /reports/export.csv
	// above stay more specific than {slug}.
	mux.HandleFunc("GET /reports/{slug}", srv.ReportDetailPage)
	mux.HandleFunc("GET /reports/{slug}/export.csv", srv.ReportDetailCSV)
	// Activity log (Task 31): filters + 50/page, CanSeePricing gate
	// inside the handler (workshop/designer 403), branch-scoped.
	mux.HandleFunc("GET /activity", srv.ActivityPage)
	// Users + permissions (Task 32): GET /users requires users.view
	// (revoking it blocks the page itself); create/permissions/branch
	// assignment are admin/owner-only inside the handlers, CSRF via
	// the router-wide RequireCSRF plus the in-handler check.
	mux.HandleFunc("GET /users", srv.UsersList)
	mux.HandleFunc("POST /users", srv.UserCreate)
	mux.HandleFunc("POST /users/{publicID}/permissions", srv.UserPermissionsUpdate)
	mux.HandleFunc("POST /users/{publicID}/branch", srv.UserBranchAssign)
	// Fixed assets + external-work costs (Task 33): dashboard tile
	// targets /assets and /costs; assets.view / external_costs.view
	// gates inside the handlers.
	mux.HandleFunc("GET /settings", srv.OrgSettingsPage)
	mux.HandleFunc("POST /settings", srv.OrgSettingsUpdate)
	// Settings center (EgyPrint gap audit): hub linking org/users/
	// activity/backup + setup wizard, numbering, WhatsApp templates,
	// appearance and branches CRUD. settings.view/manage + CSRF
	// inside the handlers.
	mux.HandleFunc("GET /settings/center", srv.SettingsCenterPage)
	mux.HandleFunc("GET /settings/setup", srv.SettingsSetupPage)
	mux.HandleFunc("GET /settings/numbering", srv.SettingsNumberingPage)
	mux.HandleFunc("POST /settings/numbering", srv.SettingsNumberingUpdate)
	mux.HandleFunc("GET /settings/whatsapp-templates", srv.SettingsWhatsAppTemplatesPage)
	mux.HandleFunc("POST /settings/whatsapp-templates", srv.SettingsWhatsAppTemplateCreate)
	mux.HandleFunc("POST /settings/whatsapp-templates/{publicID}", srv.SettingsWhatsAppTemplateUpdate)
	mux.HandleFunc("POST /settings/whatsapp-templates/{publicID}/delete", srv.SettingsWhatsAppTemplateDelete)
	mux.HandleFunc("GET /settings/appearance", srv.SettingsAppearancePage)
	mux.HandleFunc("POST /settings/appearance", srv.SettingsAppearanceUpdate)
	mux.HandleFunc("GET /settings/branches", srv.SettingsBranchesPage)
	mux.HandleFunc("POST /settings/branches", srv.SettingsBranchCreate)
	mux.HandleFunc("POST /settings/branches/{publicID}", srv.SettingsBranchUpdate)
	mux.HandleFunc("POST /settings/branches/{publicID}/delete", srv.SettingsBranchDelete)
	mux.HandleFunc("GET /settings/logo", srv.OrgLogoImage)
	// Primary colour stylesheet (2026-12-15): generated accent-token
	// overrides per tenant, resolved like the logo surfaces —
	// session, shop slug, portal token, request token.
	mux.HandleFunc("GET /theme/primary.css", srv.PrimaryColorCSS)
	mux.HandleFunc("GET /shop/{slug}/primary.css", srv.ShopPrimaryColorCSS)
	mux.HandleFunc("GET /p/{token}/primary.css", srv.PortalPrimaryColorCSS)
	mux.HandleFunc("GET /r/{token}/primary.css", srv.StorefrontRequestPrimaryColorCSS)
	mux.HandleFunc("POST /settings/currencies", srv.CurrencyUpsert)
	mux.HandleFunc("POST /invoices/{publicID}/currency", srv.InvoiceSetCurrency)
	mux.HandleFunc("GET /shop/{slug}/logo", srv.ShopLogoImage)
	mux.HandleFunc("GET /p/{token}/logo", srv.PortalLogoImage)
	mux.HandleFunc("GET /assets", srv.AssetsList)
	mux.HandleFunc("POST /assets", srv.AssetCreate)
	mux.HandleFunc("GET /costs", srv.CostsList)
	// Uploads (Task 35): die-cut files per work order, catalog paper
	// photos, authenticated attachment download by upload public_id,
	// and confirm-step delete. Permission/branch gates inside the
	// handlers; multipart CSRF via the router-wide RequireCSRF
	// (Task 27 multipart parsing) plus the in-handler check.
	mux.HandleFunc("GET /work-orders/{publicID}/die-cut", srv.DieCutFilesPage)
	mux.HandleFunc("POST /work-orders/{publicID}/die-cut", srv.DieCutUpload)
	mux.HandleFunc("GET /catalog/papers", srv.CatalogPapersPage)
	// Catalog paper create/edit (fix 1): without these a fresh
	// tenant could never add a paper from the UI; same
	// inventory.view gate as the page, inside the handlers.
	mux.HandleFunc("POST /catalog/papers", srv.CatalogPaperCreate)
	mux.HandleFunc("POST /catalog/papers/{publicID}/edit", srv.CatalogPaperUpdate)
	// Catalog product tabs (EgyPrint gap audit): details/prices/
	// ready sizes/BOM/availability over pos_products; pos.view to
	// read, pos.manage to edit, inside the handlers.
	mux.HandleFunc("GET /catalog/products", srv.CatalogProductsPage)
	mux.HandleFunc("POST /catalog/products", srv.CatalogProductCreate)
	mux.HandleFunc("GET /catalog/products/{publicID}", srv.CatalogProductPage)
	mux.HandleFunc("POST /catalog/products/{publicID}/edit", srv.CatalogProductUpdate)
	mux.HandleFunc("POST /catalog/products/{publicID}/availability", srv.CatalogProductAvailability)
	mux.HandleFunc("POST /catalog/products/{publicID}/sizes", srv.CatalogReadySizeCreate)
	mux.HandleFunc("POST /catalog/products/{publicID}/sizes/{sizeID}/delete", srv.CatalogReadySizeDelete)
	mux.HandleFunc("POST /catalog/products/{publicID}/sizes/{sizeID}/toggle", srv.CatalogReadySizeToggle)
	mux.HandleFunc("POST /catalog/products/{publicID}/bom", srv.CatalogBOMCreate)
	mux.HandleFunc("POST /catalog/products/{publicID}/bom/{bomID}/delete", srv.CatalogBOMDelete)
	mux.HandleFunc("POST /catalog/products/{publicID}/bom/{bomID}/toggle", srv.CatalogBOMToggle)
	mux.HandleFunc("POST /catalog/papers/{publicID}/stock-movement", srv.CatalogStockMovementCreate)
	// Sheet-cut calculator (EgyPrint item 5): stateless layout/cost
	// calculation + server-rendered SVG; gated inside the handlers
	// by the existing catalog screen permission (inventory.view).
	mux.HandleFunc("GET /sheet-cut-calculator", srv.SheetCutCalculatorPage)
	mux.HandleFunc("POST /sheet-cut-calculator", srv.SheetCutCalculator)
	mux.HandleFunc("POST /preferences", srv.PreferencesUpdate)
	mux.HandleFunc("GET /installation-calendar", srv.InstallationCalendarPage)
	mux.HandleFunc("POST /installation-calendar/{publicID}", srv.InstallationDateSet)
	mux.HandleFunc("GET /obligations", srv.ObligationsPage)
	mux.HandleFunc("POST /obligations", srv.ObligationCreate)
	mux.HandleFunc("POST /obligations/{publicID}/pay", srv.ObligationPay)
	mux.HandleFunc("POST /obligations/{publicID}/delete", srv.ObligationDelete)
	mux.HandleFunc("POST /catalog/papers/{publicID}/photo", srv.PaperPhotoUpload)
	mux.HandleFunc("GET /uploads/{publicID}", srv.UploadDownload)
	mux.HandleFunc("POST /uploads/{publicID}/delete", srv.UploadDelete)
	// Live order updates (Tasks L1+L2): SSE stream of stage changes,
	// session-authenticated, tenant from the session only, plus the
	// status fragment the live client re-reads on each event (stage
	// only, tenant+branch scoped, generic 404). Both GET, so
	// router-wide RequireCSRF passes them through; same-origin
	// EventSource/fetch fits the existing CSP default-src 'self'.
	// Stage transitions publish to the hub inside the transition
	// handler itself (handler.TransitionHandler). With a
	// portal_token param, /events instead serves the customer
	// portal's token-scoped subscription (Task F10, own order only).
	mux.HandleFunc("GET /events", srv.Events)
	mux.HandleFunc("GET /orders/{publicID}/status-fragment", srv.OrderStatusFragment)
	// Tenant-admin (super-admin only, enforced by the handlers'
	// requireSuperAdmin). These were missing from the router, so
	// /admin/tenants 404'd from the normal run command even after a
	// super-admin login (FIX-WIRE, Instinct Stage 1A blocker 1).
	mux.HandleFunc("/admin/tenants", srv.AdminTenants)
	mux.HandleFunc("/admin/tenants/{slug}/limits", srv.AdminTenantLimits)
	mux.HandleFunc("/admin/tenants/{slug}/suspend", srv.AdminTenantSuspend)
	// Backup/restore + business export (Stage 10, Task F6):
	// owner/admin-only own-tenant ZIP backup (consistent VACUUM
	// INTO snapshot + uploads) and validated restore (CSRF via the
	// router-wide RequireCSRF, which grants the restore-sized body
	// cap only to a proven tenant owner/admin session, plus the
	// in-handler check and confirm=1); management-gated,
	// branch-scoped CSV/JSON business export with no credentials.
	mux.HandleFunc("GET /admin/backup", srv.AdminBackup)
	mux.HandleFunc("POST /admin/restore", srv.AdminRestore)
	mux.HandleFunc("GET /export/customers.csv", srv.ExportCustomersCSV)
	mux.HandleFunc("GET /export/invoices.csv", srv.ExportInvoicesCSV)
	mux.HandleFunc("GET /export/all.json", srv.ExportAllJSON)

	// Listen first (not ListenAndServe) so PORT=0 works and the real
	// bound address can be printed. Default bind is loopback
	// (HOST=0.0.0.0 serves a network); a busy port falls through to
	// the next ones so a second double-click still opens the app.
	listener, boundPort, err := listenWithFallback(cfg.Host, cfg.Port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("PrintFlow Go listening on %s\n", listener.Addr())
	appURL := fmt.Sprintf("http://localhost:%d", boundPort)
	fmt.Printf("Open / افتح: %s  (keep this window open / سيب النافذة دي مفتوحة)\n", appURL)
	maybeOpenBrowser(cfg.NoBrowser, appURL)
	// SecurityHeaders (Task 7, wired in Task 9 — Instinct Stage 1A
	// blocker 2) is the outermost wrap so EVERY normal-run response
	// carries CSP / X-Frame-Options / nosniff, including redirects,
	// 404s, and CSRF rejections. Inside it, Recover + ErrorPages
	// (Task 38: panic and generic 404/500 become the generic Arabic
	// error page, nothing internal leaks), then router-wide CSRF
	// (Task 8): every POST must carry a valid token. RequireCSRF
	// acts only on POST, so wrapping the whole mux is safe — GETs
	// (including /favicon.ico) pass through untouched.
	if err := http.Serve(listener, middleware.SecurityHeaders(middleware.Recover(middleware.ErrorPages(srv.RequireCSRF(mux))))); err != nil {
		fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		os.Exit(1)
	}
}

// runSeed implements `server -seed`: create the first admin of the
// tenant named by PF_TENANT_SLUG, with login PF_ADMIN_LOGIN and
// password PF_ADMIN_PASSWORD (all three required). The tenant is
// resolved through the registry, so an unknown, suspended, or
// malformed slug fails clearly and creates no tenant file. On
// success it prints the tenant slug and login once — never the
// password. A duplicate login fails without overwriting (see
// seed.SeedTenantAdmin).
func runSeed() error {
	slug := strings.TrimSpace(os.Getenv("PF_TENANT_SLUG"))
	login := strings.TrimSpace(os.Getenv("PF_ADMIN_LOGIN"))
	password := os.Getenv("PF_ADMIN_PASSWORD")
	var missing []string
	if slug == "" {
		missing = append(missing, "PF_TENANT_SLUG")
	}
	if login == "" {
		missing = append(missing, "PF_ADMIN_LOGIN")
	}
	if password == "" {
		missing = append(missing, "PF_ADMIN_PASSWORD")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required env: %s", strings.Join(missing, ", "))
	}
	tenantDB, closeDBs, err := openSeedTenant(slug)
	if err != nil {
		return err
	}
	defer closeDBs()
	if err := seed.SeedTenantAdmin(tenantDB, login, password); err != nil {
		return err
	}
	fmt.Printf("seeded admin %s for tenant %s\n", login, slug)
	return nil
}

// runSeedDemo implements `server -seed-demo` (Task 37): fill the
// tenant named by PF_TENANT_SLUG with demo data matching the audit
// figures (seed.SeedDemo), then exit without serving. Like -seed it
// needs only PF_TENANT_SLUG (plus DATA_DIR) — no SESSION_SECRET, no
// port, no super-admin bootstrap side effect. The tenant must be
// empty of business data (a provisioned tenant with its owner is
// fine); a re-run after a successful seed is a no-op.
func runSeedDemo() error {
	slug := strings.TrimSpace(os.Getenv("PF_TENANT_SLUG"))
	if slug == "" {
		return fmt.Errorf("missing required env: PF_TENANT_SLUG")
	}
	tenantDB, closeDBs, err := openSeedTenant(slug)
	if err != nil {
		return err
	}
	defer closeDBs()
	if err := seed.SeedDemo(tenantDB); err != nil {
		return err
	}
	fmt.Printf("seeded demo data for tenant %s\n", slug)
	return nil
}

// openSeedTenant resolves slug through the registry for the -seed /
// -seed-demo commands, so an unknown, suspended, or malformed slug
// fails clearly and creates no tenant file. The returned close func
// releases the system DB (tenant DBs are registry-owned).
func openSeedTenant(slug string) (*sql.DB, func(), error) {
	dataDir := config.DefaultDataDir() // same resolution as the server
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("data dir: %w", err)
	}
	systemDB, err := db.OpenSystem(filepath.Join(dataDir, "system.db"))
	if err != nil {
		return nil, nil, fmt.Errorf("system db: %w", err)
	}
	tenantDB, err := tenant.NewRegistry(systemDB, dataDir).DB(slug)
	if err != nil {
		systemDB.Close()
		return nil, nil, fmt.Errorf("tenant %q: %w", slug, err)
	}
	return tenantDB, func() { systemDB.Close() }, nil
}
