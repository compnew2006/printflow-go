package handler

// App shell (owner priority 2026-12-14): one persistent side menu,
// top bar and back/breadcrumb on every authenticated page.
//
// Why injection at the auth choke point instead of converting all
// ~35 page templates to {{define "content"}}: the pages are
// standalone documents with per-page <title>/<body class> (the CSS
// is scoped by body class) rendered from ~30 heterogeneous data
// structs, several render helpers never see the request. Converting
// them would touch every handler's data type for zero user benefit
// and high regression risk. Instead the shell markup lives once in
// layout.html ("shell-open"/"shell-close" partials, next to the
// dashboard "layout"), and serveWithShell — called from RequireAuth
// and requireSuperAdmin, the two gates every authenticated page
// passes — wraps the rendered document in it. Logic and permission
// enforcement are untouched: the menu only links where the user's
// effective permissions already allow entry (display filtering,
// same rule as the dashboard tiles/checklist), simple mode hides
// the same advancedTiles set, and the super-admin gets the platform
// menu only, never dead tenant links.
//
// Only full HTML pages are wrapped: redirects, downloads/exports
// (non-HTML), SSE (/events), live fragments, print copies
// (invoice print, work ticket), the auth pages and error statuses
// (401/403/404/5xx) pass through without the shell. Validation
// re-renders (400/409/422/429) keep the shell so a form error never
// strands the user without navigation.
//
// Primary colour (2026-12-15): the same choke point also links
// the tenant's generated /theme/primary.css into <head> — after
// /static/style.css, so its accent-token overrides win — on every
// authenticated HTML page, including the shell-excluded print
// copies, ticket and change-password page (a tenant's colour
// belongs on its invoice print too). Streaming/download/fragment
// paths and the public shop/portal/request surfaces are skipped:
// those templates link their own slug/token-scoped primary.css.
// The super-admin has no tenant, so platform pages keep the
// default green and never link a stylesheet that would 403.

import (
	"bytes"
	"html/template"
	"log"
	"net/http"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/limits"
	"printflow-go/internal/store"
	"printflow-go/internal/templates"
)

var shellTemplate = template.Must(template.New("shell").Parse(templates.LayoutHTML))

// shellNavItem is one side-menu link. Screen/Op name the permission
// that gates the target page; the item renders only when the user
// effectively holds it.
type shellNavItem struct {
	Label  string
	Href   string
	Screen string
	Op     string
	Active bool
}

type shellNavGroup struct {
	Label string
	Items []shellNavItem
}

// shellNav is the tenant menu: the dashboard tiles grouped
// (مبيعات/إنتاج/مخزون/مالية/إدارة) plus the section pages that
// have no tile (scan, counters, VAT report). Every href is a real
// route in cmd/server/main.go.
var shellNav = []shellNavGroup{
	{Label: "الرئيسية", Items: []shellNavItem{
		{Label: "لوحة التحكم", Href: "/", Screen: "dashboard", Op: "view"},
	}},
	{Label: "مبيعات", Items: []shellNavItem{
		{Label: "نقطة البيع", Href: "/pos", Screen: "pos", Op: "view"},
		{Label: "عروض الأسعار", Href: "/quotations", Screen: "quotations", Op: "view"},
		{Label: "الفواتير", Href: "/invoices", Screen: "invoices", Op: "view"},
		{Label: "العملاء", Href: "/customers", Screen: "customers", Op: "view"},
		{Label: "المتابعات", Href: "/follow-ups", Screen: "followups", Op: "view"},
		{Label: "طلبات المتجر", Href: "/storefront-requests", Screen: "storefront", Op: "view"},
		{Label: "إدارة المتجر", Href: "/store-admin", Screen: "storefront", Op: "manage"},
	}},
	{Label: "إنتاج", Items: []shellNavItem{
		{Label: "أمر شغل جديد", Href: "/work-orders/new", Screen: "work_orders", Op: "view"},
		{Label: "تتبع أوامر الشغل", Href: "/work-orders", Screen: "tracking", Op: "view"},
		{Label: "تقويم التركيب", Href: "/installation-calendar", Screen: "tracking", Op: "view"},
		{Label: "مسح باركود الورشة", Href: "/scan", Screen: "workshop", Op: "scan"},
		{Label: "عدادات الماكينات", Href: "/counters", Screen: "counters", Op: "view"},
		{Label: "حاسبة تقطيع الفرخ", Href: "/sheet-cut-calculator", Screen: "inventory", Op: "view"},
	}},
	{Label: "مخزون", Items: []shellNavItem{
		{Label: "الخامات والمخزون", Href: "/catalog/papers", Screen: "inventory", Op: "view"},
		{Label: "منتجات الكتالوج", Href: "/catalog/products", Screen: "pos", Op: "view"},
		{Label: "الموردون", Href: "/suppliers", Screen: "suppliers", Op: "view"},
		{Label: "أوامر الشراء", Href: "/purchase-orders", Screen: "purchase_orders", Op: "view"},
	}},
	{Label: "مالية", Items: []shellNavItem{
		{Label: "الخزينة", Href: "/treasury", Screen: "treasury", Op: "view"},
		{Label: "المصروفات", Href: "/expenses", Screen: "expenses", Op: "view"},
		{Label: "الالتزامات المتكررة", Href: "/obligations", Screen: "expenses", Op: "view"},
		{Label: "تكاليف شغل خارجي", Href: "/costs", Screen: "external_costs", Op: "view"},
		{Label: "الأصول الثابتة", Href: "/assets", Screen: "assets", Op: "view"},
		{Label: "التقارير", Href: "/reports", Screen: "reports", Op: "view"},
		{Label: "تقرير ضريبة القيمة المضافة", Href: "/reports/vat", Screen: "reports", Op: "view"},
	}},
	{Label: "إدارة", Items: []shellNavItem{
		{Label: "الموظفون والمرتبات", Href: "/employees", Screen: "employees", Op: "view"},
		{Label: "المستخدمون والصلاحيات", Href: "/users", Screen: "users", Op: "view"},
		{Label: "سجل النشاط", Href: "/activity", Screen: "activity", Op: "view"},
		{Label: "مركز الإعدادات", Href: "/settings/center", Screen: "settings", Op: "view"},
		// Every settings section needs its own item (fix 4 for
		// appearance, polish Group C for the rest, 2026-12-16):
		// without one, /settings/branches|numbering|
		// whatsapp-templates|setup longest-prefix-match /settings
		// and the sub-bar/side menu mark «إعدادات المؤسسة» active
		// on a page that is not org settings. Gated by
		// settings.view, each section page's own gate.
		{Label: "معالج الإعداد", Href: "/settings/setup", Screen: "settings", Op: "view"},
		{Label: "الفروع", Href: "/settings/branches", Screen: "settings", Op: "view"},
		{Label: "ترقيم الفواتير", Href: "/settings/numbering", Screen: "settings", Op: "view"},
		{Label: "قوالب واتساب", Href: "/settings/whatsapp-templates", Screen: "settings", Op: "view"},
		{Label: "المظهر", Href: "/settings/appearance", Screen: "settings", Op: "view"},
		{Label: "إعدادات المؤسسة", Href: "/settings", Screen: "users", Op: "view"},
	}},
}

// shellPlatformNav is the super-admin menu: the system account
// manages print shops and has no shop of its own, so tenant links
// would all dead-end on the tenant-only guard (same rule as
// superAdminTiles on the dashboard).
var shellPlatformNav = []shellNavGroup{
	{Label: "المنصة", Items: []shellNavItem{
		{Label: "إدارة المطابع", Href: "/admin/tenants"},
		{Label: "لوحة التحكم", Href: "/"},
	}},
}

var shellRoleLabels = map[string]string{
	"owner": "مالك", "admin": "أدمن", "management": "إدارة",
	"employee": "موظف", "workshop": "ورشة", "designer": "مصمم",
	"super_admin": "إدارة عامة",
}

// shellData is the layout.html shell-open partial's data.
type shellData struct {
	OrgName       string
	UserName      string
	RoleLabel     string
	CSRFToken     string
	Path          string
	Groups        []shellNavGroup
	ShowSearch    bool
	ShowPrefs     bool
	SimpleMode    bool
	HideAmounts   bool
	BackHref      string
	BackLabel     string
	CrumbCurrent  string
	Theme         string
	Apps          []shellApp
	CurrentApp    string
	SubBar        []shellNavItem
	Favorites     []shellNavItem
	Notifications []string
	IsSuperAdmin  bool
	Suggestions   []string
}
type shellApp struct {
	Label, Href, Icon string
	Active            bool
}

// shellExcludedPath reports whether path must never carry the shell
// even when authenticated: auth pages (nav would bounce a
// must-change user straight back), the SSE stream and live
// fragments (not documents), print copies, and file downloads.
func shellExcludedPath(p string) bool {
	switch p {
	case "/login", "/logout", "/change-password", "/events", "/favicon.ico":
		return true
	}
	if strings.HasSuffix(p, "/status-fragment") ||
		strings.HasSuffix(p, "/print") ||
		strings.HasSuffix(p, "/ticket") {
		return true
	}
	for _, prefix := range []string{
		"/p/", "/r/", "/shop/", "/uploads/", "/export/",
		"/admin/backup", "/admin/restore", "/static/",
	} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// shellStatus reports whether a response status is a page the shell
// belongs on: success plus validation re-renders. Redirects, auth
// refusals and errors keep their exact current bodies.
func shellStatus(status int) bool {
	switch status {
	case http.StatusOK, http.StatusBadRequest, http.StatusConflict,
		http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		return true
	}
	return false
}

// primaryColorExcludedPath reports whether path must not get the
// /theme/primary.css link injected: streams, downloads, fragments
// (not documents), the auth entry pages (no tenant resolved yet),
// and the public surfaces that link their own scoped stylesheet.
func primaryColorExcludedPath(p string) bool {
	switch p {
	case "/login", "/logout", "/events", "/favicon.ico", "/theme/primary.css":
		return true
	}
	if strings.HasSuffix(p, "/status-fragment") {
		return true
	}
	for _, prefix := range []string{
		"/p/", "/r/", "/shop/", "/uploads/", "/export/",
		"/admin/backup", "/admin/restore", "/static/",
	} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// serveWithShell runs next (already authenticated as user), wraps
// a full HTML page response in the app shell when it belongs
// there, and links the tenant primary-colour stylesheet into
// <head>. Everything else streams through untouched.
func (s *Server) serveWithShell(w http.ResponseWriter, r *http.Request, user *auth.User, next http.HandlerFunc) {
	wrapShell := !shellExcludedPath(r.URL.Path)
	linkPrimary := user.Role != "super_admin" && !primaryColorExcludedPath(r.URL.Path)
	if !wrapShell && !linkPrimary {
		next(w, r)
		return
	}
	sw := &shellWriter{ResponseWriter: w, wrapShell: wrapShell, linkPrimary: linkPrimary}
	next(sw, r)
	sw.finish(func() (string, string, bool) {
		return s.renderShell(r, user)
	})
}

// renderShell builds the shell-open/shell-close markup for this
// request. Every lookup degrades instead of failing the page: a
// prefs/permissions/org-name error falls back to defaults (the page
// itself already rendered), matching renderDashboard's rule.
func (s *Server) renderShell(r *http.Request, user *auth.User) (string, string, bool) {
	sqldb, err := s.sessionDB(r)
	if err != nil {
		log.Printf("shell session db: %v", err)
	}
	csrfToken, err := s.sessionCSRFToken(r)
	if err != nil {
		log.Printf("shell csrf: %v", err)
	}
	data := shellData{
		UserName:  user.Name,
		RoleLabel: shellRoleLabels[user.Role],
		CSRFToken: csrfToken,
		Path:      r.URL.Path,
	}
	if user.Role == "super_admin" {
		data.IsSuperAdmin = true
		data.OrgName = "إدارة المنصة"
		data.Groups = shellGroups(shellPlatformNav, nil, user, false, r.URL.Path)
	} else {
		data.OrgName = s.shellOrgName(r)
		var prefs store.UserPrefs
		if sqldb != nil {
			st := store.NewStore(sqldb, limits.Limits{})
			if p, err := st.GetUserPrefs(r.Context(), user.ID); err != nil {
				log.Printf("shell prefs: %v", err)
			} else {
				prefs = p
			}
		}
		data.ShowPrefs = true
		data.SimpleMode = prefs.SimpleMode
		data.HideAmounts = prefs.HideAmounts
		effective, err := auth.EffectivePermissions(sqldb, user)
		if err != nil {
			log.Printf("shell permissions: %v", err)
			effective = nil // shellGroups falls back to role defaults
		}
		data.Groups = shellGroups(shellNav, effective, user, prefs.SimpleMode, r.URL.Path)
		data.ShowSearch = shellAllowed(effective, user, "customers", "view")
	}
	data.Theme = "light"
	if user.Role != "super_admin" && sqldb != nil {
		st := store.NewStore(sqldb, limits.Limits{})
		if prefs, err := st.GetUserPrefs(r.Context(), user.ID); err == nil {
			data.Theme = prefs.Theme
			for _, href := range strings.Split(prefs.Favorites, ",") {
				for _, g := range data.Groups {
					for _, it := range g.Items {
						if it.Href == href {
							data.Favorites = append(data.Favorites, it)
						}
					}
				}
			}
		}
		rows, err := sqldb.QueryContext(r.Context(), "SELECT template || ' — ' || status FROM notifications ORDER BY id DESC LIMIT 8")
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var n string
				if rows.Scan(&n) == nil {
					data.Notifications = append(data.Notifications, n)
				}
			}
		}
	}
	data.Apps, data.CurrentApp, data.SubBar = shellApps(data.Groups, r.URL.Path)
	data.BackHref, data.BackLabel, data.CrumbCurrent = shellBack(r.URL.Path, data.Groups)
	var open, closeBuf bytes.Buffer
	if err := shellTemplate.ExecuteTemplate(&open, "shell-open", data); err != nil {
		log.Printf("shell render: %v", err)
		return "", "", false
	}
	if err := shellTemplate.ExecuteTemplate(&closeBuf, "shell-close", data); err != nil {
		log.Printf("shell render close: %v", err)
		return "", "", false
	}
	return open.String(), closeBuf.String(), true
}

// tenantShopName is the tenant's real shop name (the tenants row
// name in registry mode), or "" when there is none — legacy mode,
// no session, or a lookup failure. Callers that need a display
// fallback add their own; callers that prefill a form field use
// this so a generic fallback is never written as data.
func (s *Server) tenantShopName(r *http.Request) string {
	if s.Reg == nil {
		return ""
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil || c.Value == "" {
		return ""
	}
	_, slug, err := s.Reg.SessionDB(c.Value)
	if err != nil || slug == "" || slug == "system" {
		return ""
	}
	var name string
	err = s.Reg.SystemDB().QueryRowContext(r.Context(),
		"SELECT name FROM tenants WHERE slug = ?", slug).Scan(&name)
	if err != nil {
		log.Printf("shell org name: %v", err)
		return ""
	}
	return name
}

// shellOrgName is the tenant's display name for the top bar: the
// tenants row name in registry mode (org settings may supersede it
// later), the storefront's legacy fallback otherwise.
func (s *Server) shellOrgName(r *http.Request) string {
	if s.Reg == nil {
		return "المطبعة"
	}
	if name := s.tenantShopName(r); name != "" {
		return name
	}
	return "PrintFlow"
}

// shellAllowed reports whether the menu item gated by screen.op is
// shown: effective permissions when available, role defaults as the
// fail-closed fallback (auth.HasPermission's own fallback shape).
func shellAllowed(effective map[string]bool, user *auth.User, screen, op string) bool {
	if effective != nil {
		return effective[auth.PermissionKey(screen, op)]
	}
	return auth.RoleDefault(user.Role, screen, op)
}

// shellGroups filters nav to the items this user may open (and, in
// simple mode, drops the advancedTiles set the dashboard hides),
// marks the active item by longest href-prefix match, and drops
// groups left empty. A nil effective map means role defaults only
// (platform nav items carry no permission and always show).
func shellGroups(nav []shellNavGroup, effective map[string]bool, user *auth.User, simple bool, path string) []shellNavGroup {
	// Active = longest matching href, computed over the full nav so
	// /work-orders/new beats /work-orders and /reports/vat beats
	// /reports even when the winner itself is filtered out.
	activeHref := ""
	// Detail pages with no nav item of their own map to their
	// parent section: a proof belongs to work-order tracking.
	if strings.HasPrefix(path, "/proofs/") {
		activeHref = "/work-orders"
	}
	for _, g := range nav {
		for _, item := range g.Items {
			if shellPathMatches(item.Href, path) && len(item.Href) > len(activeHref) {
				activeHref = item.Href
			}
		}
	}
	var out []shellNavGroup
	for _, g := range nav {
		group := shellNavGroup{Label: g.Label}
		for _, item := range g.Items {
			// Simple mode hides advanced items — except the one
			// for the page being viewed: treasury/expenses in
			// simple mode otherwise carried no active sidebar
			// item or sub-bar chip at all and the sub-bar fell
			// back to الرئيسية (polish Group C, 2026-12-16).
			if simple && advancedTiles[item.Href] && item.Href != activeHref {
				continue
			}
			if item.Screen != "" && !shellAllowed(effective, user, item.Screen, item.Op) {
				continue
			}
			item.Active = item.Href == activeHref
			group.Items = append(group.Items, item)
		}
		if len(group.Items) > 0 {
			out = append(out, group)
		}
	}
	return out
}

func shellPathMatches(href, path string) bool {
	if href == "/" {
		return path == "/"
	}
	return path == href || strings.HasPrefix(path, href+"/")
}

// shellInnerLabels names known detail pages for the breadcrumb's
// current crumb (the back link itself is the parent section).
var shellInnerLabels = []struct{ prefix, label string }{
	{"/customers/", "ملف العميل"},
	{"/invoices/", "فاتورة"},
	{"/purchase-orders/", "أمر شراء"},
}

// shellBack resolves the history-independent back link + breadcrumb
// current label for path: a section page goes back to the
// dashboard, a detail page back to its parent section, the
// dashboard itself has no back link. Parent resolution uses the
// full nav (not the filtered groups) so the back target is stable
// even when the section item is hidden from this user's menu.
func shellBack(path string, _ []shellNavGroup) (href, label, current string) {
	if path == "/" {
		return "", "", ""
	}
	// Detail pages under a section: longest nav href that is a
	// strict prefix parent.
	parentHref, parentLabel := "", ""
	sectionLabel := ""
	for _, nav := range [][]shellNavGroup{shellNav, shellPlatformNav} {
		for _, g := range nav {
			for _, item := range g.Items {
				if item.Href == path {
					sectionLabel = item.Label
				}
				if item.Href != "/" && strings.HasPrefix(path, item.Href+"/") &&
					len(item.Href) > len(parentHref) {
					parentHref, parentLabel = item.Href, item.Label
				}
			}
		}
	}
	if parentHref != "" {
		current = ""
		for _, inner := range shellInnerLabels {
			if strings.HasPrefix(path, inner.prefix) {
				current = inner.label
			}
		}
		if strings.HasSuffix(path, "/proofs") {
			current = "البروفات"
		} else if strings.HasSuffix(path, "/shipments") {
			current = "الشحن والتسليم"
		} else if strings.HasSuffix(path, "/die-cut") {
			current = "ملفات القص"
		}
		return parentHref, parentLabel, current
	}
	if strings.HasPrefix(path, "/invoices/") {
		return "/work-orders", "تتبع أوامر الشغل", "فاتورة"
	}
	// Section page (or anything else): back to the dashboard.
	return "/", "لوحة التحكم", sectionLabel
}

// shellWriter buffers a page response until it can decide whether
// the shell applies (status + HTML content type), then either
// injects the shell around <body>…</body> or streams the original
// bytes. Non-page responses (redirects, downloads, SSE) are
// flushed through at the first write.
type shellWriter struct {
	http.ResponseWriter
	status      int
	decided     bool
	stream      bool
	buf         bytes.Buffer
	wrapShell   bool
	linkPrimary bool
}

func (sw *shellWriter) WriteHeader(status int) {
	if sw.status != 0 || sw.decided {
		return
	}
	sw.status = status
}

func (sw *shellWriter) Write(p []byte) (int, error) {
	if sw.status == 0 {
		sw.status = http.StatusOK
	}
	if !sw.decided {
		sw.decided = true
		ct := sw.Header().Get("Content-Type")
		if ct == "" {
			ct = http.DetectContentType(p)
		}
		// Buffer HTML pages we may wrap or link (shellStatus:
		// success + validation re-renders); redirects, errors
		// and non-HTML stream byte-identical — a generic 404
		// must stay indistinguishable, colour link or not.
		sw.stream = !shellStatus(sw.status) ||
			!strings.HasPrefix(ct, "text/html")
		if sw.stream {
			sw.ResponseWriter.WriteHeader(sw.status)
		}
	}
	if sw.stream {
		return sw.ResponseWriter.Write(p)
	}
	return sw.buf.Write(p)
}

// Flush passes through once streaming; while buffering it is a
// no-op (the page is sent whole at finish). An undecided flush
// (a streaming handler) forces streaming so SSE-style handlers are
// never held back — /events is already excluded by path, this is
// belt and braces.
func (sw *shellWriter) Flush() {
	if !sw.decided {
		sw.decided = true
		sw.stream = true
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		sw.ResponseWriter.WriteHeader(sw.status)
	}
	if sw.stream {
		if f, ok := sw.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// finish sends the buffered page, wrapping it in the shell when the
// document has a <body> to wrap. build is called lazily, only for
// pages that actually get the shell.
func (sw *shellWriter) finish(build func() (open, close string, ok bool)) {
	if sw.stream {
		return
	}
	if sw.status == 0 {
		sw.status = http.StatusOK
	}
	body := sw.buf.Bytes()
	if len(body) == 0 {
		sw.ResponseWriter.WriteHeader(sw.status)
		return
	}
	modified := false
	if sw.linkPrimary && shellStatus(sw.status) {
		if linked, done := primaryColorLink(body); done {
			body, modified = linked, true
		}
	}
	if sw.wrapShell && shellStatus(sw.status) {
		if open, closeMarkup, ok := build(); ok {
			if wrapped, done := shellWrap(body, open, closeMarkup); done {
				body, modified = wrapped, true
			}
		}
	}
	if modified {
		sw.Header().Del("Content-Length")
		if sw.Header().Get("Content-Type") == "" {
			sw.Header().Set("Content-Type", "text/html; charset=utf-8")
		}
	}
	sw.ResponseWriter.WriteHeader(sw.status)
	_, _ = sw.ResponseWriter.Write(body)
}

// shellWrap inserts open right after the <body …> tag and close
// right before </body>. No body tag = not a document we wrap.
func shellWrap(body []byte, open, closeMarkup string) ([]byte, bool) {
	start := bytes.Index(body, []byte("<body"))
	if start < 0 {
		return body, false
	}
	gt := bytes.IndexByte(body[start:], '>')
	if gt < 0 {
		return body, false
	}
	insertAt := start + gt + 1
	end := bytes.LastIndex(body, []byte("</body>"))
	if end < insertAt {
		return body, false
	}
	var out bytes.Buffer
	out.Grow(len(body) + len(open) + len(closeMarkup))
	out.Write(body[:insertAt])
	out.WriteString("\n")
	out.WriteString(open)
	out.Write(body[insertAt:end])
	out.WriteString(closeMarkup)
	out.Write(body[end:])
	return out.Bytes(), true
}

func shellApps(groups []shellNavGroup, path string) ([]shellApp, string, []shellNavItem) {
	icons := map[string]string{"الرئيسية": "⌂", "مبيعات": "◉", "إنتاج": "⚙", "مخزون": "▦", "مالية": "◈", "إدارة": "☰", "المنصة": "⬢"}
	var apps []shellApp
	current := ""
	var sub []shellNavItem
	for _, g := range groups {
		href := "/"
		if len(g.Items) > 0 {
			href = g.Items[0].Href
		}
		active := false
		for _, it := range g.Items {
			// it.Active (not a fresh path match) so aliased
			// detail pages (/proofs/{id} -> tracking) and the
			// simple-mode-kept active item pick their group.
			if it.Active || shellPathMatches(it.Href, path) {
				active = true
				current = g.Label
				sub = g.Items
			}
		}
		apps = append(apps, shellApp{g.Label, href, icons[g.Label], active})
	}
	// EgyPrint-style 8-app launcher: pad with the deferred accounting
	// app shown disabled-by-absence is dishonest, so only real apps.
	if current == "" && len(groups) > 0 {
		current = groups[0].Label
		sub = groups[0].Items
	}
	return apps, current, sub
}

// primaryColorLink inserts the tenant colour stylesheet link
// right after the /static/style.css link (so its overrides win
// at equal specificity), or before </head> when a page has no
// style.css link. A document without </head> (fragment) or one
// already linking primary.css is left byte-identical.
func primaryColorLink(body []byte) ([]byte, bool) {
	const link = `<link rel="stylesheet" href="/theme/primary.css">`
	if bytes.Contains(body, []byte(`href="/theme/primary.css"`)) {
		return body, false
	}
	if i := bytes.Index(body, []byte(`href="/static/style.css">`)); i >= 0 {
		at := i + len(`href="/static/style.css">`)
		out := make([]byte, 0, len(body)+len(link)+1)
		out = append(out, body[:at]...)
		out = append(out, '\n')
		out = append(out, link...)
		out = append(out, body[at:]...)
		return out, true
	}
	if i := bytes.Index(body, []byte("</head>")); i >= 0 {
		out := make([]byte, 0, len(body)+len(link)+1)
		out = append(out, body[:i]...)
		out = append(out, link...)
		out = append(out, '\n')
		out = append(out, body[i:]...)
		return out, true
	}
	return body, false
}
