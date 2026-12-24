// Package templates embeds the HTML templates served by the handlers.
// Templates live here (not in a handler package) so they can be embedded
// with go:embed, which cannot reference parent directories.
package templates

import _ "embed"

//go:embed login.html
var LoginHTML string

// LandingHTML is the public marketing page (anonymous GET /):
// features + published pricing, no tenant data, no cookie.
//
//go:embed landing.html
var LandingHTML string

//go:embed admin_tenants.html
var AdminTenantsHTML string

//go:embed change_password.html
var ChangePasswordHTML string

//go:embed workshop.html
var WorkshopHTML string

//go:embed management.html
var ManagementHTML string

//go:embed workorder.html
var WorkOrderHTML string

//go:embed invoice.html
var InvoiceHTML string

// InvoicePrintHTML is the customer print copy (Task 36): no nav,
// anchor, form, script or image; the only <link> is the stylesheet
// carrying the scoped print CSS (body.invoice-print-page).
//
//go:embed invoice_print.html
var InvoicePrintHTML string

//go:embed customers.html
var CustomersHTML string

//go:embed invoices.html
var InvoicesHTML string

//go:embed customer_profile.html
var CustomerProfileHTML string

//go:embed suppliers.html
var SuppliersHTML string

//go:embed expenses.html
var ExpensesHTML string

//go:embed treasury.html
var TreasuryHTML string

// LayoutHTML is the shared page shell: it defines the "layout"
// template (dashboard document rendering dashboard.html's
// "content") plus the app-shell partials "shell-open"/"shell-close"
// (side menu, top bar, back/breadcrumb) that handler.serveWithShell
// wraps around every authenticated page (2026-12-14).
// The stylesheet itself is embedded by the static package at the
// repository root — go:embed cannot reference parent directories, so
// it cannot be embedded from here.
//
//go:embed layout.html
var LayoutHTML string

// DashboardHTML is the dashboard content (Task 9): the 4 KPI cards
// and 15 navigation tiles, defining the "content" template the
// layout renders.
//
//go:embed dashboard.html
var DashboardHTML string

//go:embed tracking.html
var TrackingHTML string

//go:embed employees.html
var EmployeesHTML string

//go:embed counters.html
var CountersHTML string

//go:embed quotations.html
var QuotationsHTML string

//go:embed reports.html
var ReportsHTML string

// VATReportHTML is the Stage 10 F7 VAT report page (output −
// recorded input, equal-length comparison), styled by the
// reports-page CSS.
//
//go:embed vat_report.html
var VATReportHTML string

// ReportDetailHTML is the uniform operational-report page (reports
// index): one table set + notes + CSV link, styled by the existing
// reports-page CSS.
//
//go:embed report_detail.html
var ReportDetailHTML string

//go:embed activity.html
var ActivityHTML string

//go:embed users.html
var UsersHTML string

//go:embed assets.html
var AssetsHTML string

//go:embed costs.html
var CostsHTML string

//go:embed diecut.html
var DieCutHTML string

//go:embed catalog.html
var CatalogHTML string

// CatalogProductsHTML is the catalog product list (EgyPrint gap
// audit: product tabs + ready sizes + availability) over the
// existing pos_products rows, inactive included and marked.
//
//go:embed catalog_products.html
var CatalogProductsHTML string

// CatalogProductHTML is one catalog product's tabbed page
// (details/prices/ready sizes/BOM/availability), server-rendered
// tabs, no JavaScript.
//
//go:embed catalog_product.html
var CatalogProductHTML string

// PortalHTML is the customer portal page (Tasks F1+F2): Arabic RTL,
// no JavaScript, no admin navigation — the customer's own quotes,
// proofs (approve/reject), invoices and in-production jobs only.
//
//go:embed portal.html
var PortalHTML string

// PortalInvoiceHTML is one finalised invoice as the portal customer
// sees it (Task F1): lines + totals, nothing internal.
//
//go:embed portal_invoice.html
var PortalInvoiceHTML string

// PortalLinkHTML is the one-time management page showing a freshly
// issued portal link (Task F1). The raw token renders here once and
// is stored nowhere.
//
//go:embed portal_link.html
var PortalLinkHTML string

// ErrorHTML is the generic error page (Task 38): rendered for the
// generic 403/404/500 responses only, with a fixed Arabic message —
// no error text, path, stack, or version ever reaches it.
//
//go:embed error.html
var ErrorHTML string

// ProofsHTML is the management/designer proofs page (Task F2):
// version list + upload form for one work order.
//
//go:embed proofs.html
var ProofsHTML string

// WorkTicketHTML is the printable work ticket (Task F2), rendered
// only when the latest proof is customer-approved.
//
//go:embed work_ticket.html
var WorkTicketHTML string

// FollowUpsHTML is the management chase list (Task F3): quiet
// quotes + unchased overdue invoices ranked by value, with the
// WhatsApp reminder action per row.
//
//go:embed followups.html
var FollowUpsHTML string

// PurchaseOrdersHTML is the management purchase-order list + create
// form (Task F5).
//
//go:embed purchase_orders.html
var PurchaseOrdersHTML string

// PurchaseOrderHTML is one PO's detail page with per-line partial
// receiving forms (Task F5).
//
//go:embed purchase_order.html
var PurchaseOrderHTML string

// ShipmentsHTML is the management shipment/delivery page for one
// work order (Task F8): parcels, auditable corrections, add form.
//
//go:embed shipments.html
var ShipmentsHTML string

// ScanHTML is the workshop floor-scan page (Task F9): the JOB- code
// form plus the measured labour minutes after a scan.
//
//go:embed scan.html
var ScanHTML string

// POSHTML is the POS cashier page (EgyPrint item 1): product grid +
// search, dimension dialog for area products, cart, checkout, shift
// open/close reconciliation, refunds and settings — server-rendered
// Arabic RTL; /static/pos.js adds F2/F9, the numpad and modal
// dialogs as progressive enhancement (forms work without it).
//
//go:embed pos.html
var POSHTML string

// POSShiftHTML is the POS shift detail page (operations / by-method
// / reconciliation tabs over one shift, open or closed).
//
//go:embed pos_shift.html
var POSShiftHTML string

// POSReportsHTML is the POS reports page (sales by payment method,
// terminal and day over an inclusive period).
//
//go:embed pos_reports.html
var POSReportsHTML string

// ShopHTML is the public storefront page (EgyPrint item 2): tenant
// name + custom-print request form, Arabic RTL, no account, no
// prices — staff price the request and the customer approves price
// and proof from the request-scoped link.
//
//go:embed shop.html
var ShopHTML string

// StorefrontRequestsHTML is the staff storefront inbox (EgyPrint
// item 2): price / reject / convert actions per request.
//
//go:embed storefront_requests.html
var StorefrontRequestsHTML string

// StorefrontRequestHTML is the request-scoped page (migration 043):
// exactly one storefront request — its quote, proof decision and pay
// note — never customer history, and no customer name/phone (the
// submitter proved no identity).
//
//go:embed storefront_request.html
var StorefrontRequestHTML string

// SheetCutHTML is the sheet-cut calculator page (EgyPrint item 5):
// sheet/piece/kerf/qty/price form, result figures and the
// server-rendered SVG cutting layout — no JavaScript, no inline
// style (body.sheetcut-page in /static/style.css).
//
//go:embed sheetcut.html
var SheetCutHTML string

// ObligationsHTML is the recurring-obligations page (EgyPrint
// item 6): create, reminder state, pay (records a normal expense),
// delete.
//
//go:embed obligations.html
var ObligationsHTML string

// InstallationCalendarHTML is the installation calendar (EgyPrint
// item 6): a month of scheduled installations on existing orders,
// plus open orders still missing a date.
//
//go:embed installation_calendar.html
var InstallationCalendarHTML string

// OrgSettingsHTML is the organization settings page (owner order
// 2026-12-14): shop identity + logo shown on invoices, storefront
// and portal.
//
//go:embed org_settings.html
var OrgSettingsHTML string

// SettingsCenterHTML is the settings center (hub + setup wizard +
// numbering + WhatsApp templates + appearance + branches), one
// template rendering every section.
//
//go:embed settings_center.html
var SettingsCenterHTML string
// StoreAdminHTML is the store admin page (EgyPrint gap audit
// 2026-12-14): settings, banners, works, product categories, FAQs,
// delivery zones and coupons behind storefront.manage.
//
//go:embed store_admin.html
var StoreAdminHTML string
