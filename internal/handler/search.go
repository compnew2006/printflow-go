package handler

import (
	"fmt"
	"html"
	"log"
	"net/http"
	"strings"

	"printflow-go/internal/auth"
	"printflow-go/internal/store"
)

// GlobalSearch: customers, invoices, products and screens. Draft
// invoices are included and labelled «مسودة» (owner defect
// 2026-12-14): a draft has no number yet, so it is matched by its
// customer name, by the word «مسودة» itself, or by its public ID —
// never only by a number it does not have. The invoice section is
// scoped exactly like InvoicesList — invoices.view gate, session
// branch scope, creator-only unless canViewAnyInvoice — so search
// can never widen what the invoice list/detail would show (a
// workshop or other-branch user enumerates nothing).
func (s *Server) GlobalSearch(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.pageStore(w, r, "البحث للمطبعات بس")
		_ = st
		if !ok {
			return
		}
		user := UserFromContext(r)
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		// Invoice visibility, resolved before any output so a scope
		// error is a clean 500, not a half-written page.
		canInvoices, err := auth.HasPermission(sqldb, user, "invoices", "view")
		if err != nil {
			log.Printf("invoices.view check: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		var invScope store.BranchScope
		var creatorID int64
		if canInvoices {
			sc, ok := sessionBranchScope(w, r, sqldb)
			if !ok {
				return
			}
			invScope = sc
			if !canViewAnyInvoice(sqldb, user) {
				creatorID = user.ID
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!DOCTYPE html><html lang=\"ar\" dir=\"rtl\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>بحث — PrintFlow</title><link rel=\"stylesheet\" href=\"/static/style.css\"></head><body><main class=\"page\"><h1>نتائج البحث عن «%s»</h1>", html.EscapeString(q))
		if q == "" {
			fmt.Fprint(w, "<p class=\"empty-state\">اكتب اسم عميل أو رقم فاتورة أو منتج أو شاشة.</p></main></body></html>")
			return
		}
		like := "%" + q + "%"
		sections := []struct{ title, query, href string }{
			{"العملاء", "SELECT name,public_id FROM customers WHERE name LIKE ? OR phone LIKE ? LIMIT 20", "/customers/"},
			{"المنتجات", "SELECT name,'' FROM pos_products WHERE name LIKE ? OR name LIKE ? LIMIT 20", "/pos"},
			{"الورق والخامات", "SELECT name,'' FROM papers WHERE name LIKE ? OR name LIKE ? LIMIT 20", "/catalog/papers"},
		}
		found := false
		renderSection := func(title string, items []string) {
			if len(items) > 0 {
				found = true
				fmt.Fprintf(w, "<section class=\"card\"><h2>%s</h2><ul>%s</ul></section>", title, strings.Join(items, ""))
			}
		}
		for _, sec := range sections {
			rows, err := sqldb.QueryContext(r.Context(), sec.query, like, like)
			if err != nil {
				continue
			}
			var items []string
			for rows.Next() {
				var n, id string
				if rows.Scan(&n, &id) == nil {
					href := sec.href
					if id != "" {
						href += id
					}
					items = append(items, fmt.Sprintf("<li><a href=\"%s\">%s</a></li>", html.EscapeString(href), html.EscapeString(n)))
				}
			}
			rows.Close()
			renderSection(sec.title, items)
		}
		// Invoices, drafts included: match number, public ID, or
		// customer name; the word «مسودة» matches every draft.
		// The label names the customer and marks drafts «مسودة»
		// instead of showing a number the draft does not have.
		draftWord := 0
		if strings.Contains(q, "مسودة") {
			draftWord = 1
		}
		invQuery := `
			SELECT i.public_id, COALESCE(i.number, ''), i.status, COALESCE(c.name, '')
			FROM invoices i LEFT JOIN customers c ON c.id = i.customer_id
			WHERE (i.number LIKE ? OR i.public_id LIKE ? OR c.name LIKE ?
			   OR (? = 1 AND i.status = 'draft'))
			   AND (? = 0 OR i.created_by = ?)`
		invArgs := []any{like, like, like, draftWord, creatorID, creatorID}
		if clause, cargs := store.BranchScopeClause(invScope); clause != "" {
			invQuery += " AND i." + clause
			invArgs = append(invArgs, cargs...)
		}
		invQuery += " ORDER BY i.id DESC LIMIT 20"
		var rows interface {
			Next() bool
			Scan(...any) error
			Close() error
		}
		if canInvoices {
			dbRows, err := sqldb.QueryContext(r.Context(), invQuery, invArgs...)
			if err == nil {
				rows = dbRows
			}
		}
		if rows != nil {
			var items []string
			for rows.Next() {
				var publicID, number, status, customer string
				if rows.Scan(&publicID, &number, &status, &customer) != nil {
					continue
				}
				label := "فاتورة " + number
				if status == "draft" {
					label = "مسودة"
				}
				if customer != "" {
					label += " — " + customer
				}
				items = append(items, fmt.Sprintf("<li><a href=\"/invoices/%s\">%s</a></li>",
					html.EscapeString(publicID), html.EscapeString(label)))
			}
			rows.Close()
			renderSection("الفواتير", items)
		}
		// Screens
		var screens []string
		for _, g := range shellNav {
			for _, it := range g.Items {
				if strings.Contains(it.Label, q) {
					screens = append(screens, fmt.Sprintf("<li><a href=\"%s\">%s</a></li>", it.Href, html.EscapeString(it.Label)))
				}
			}
		}
		renderSection("الشاشات", screens)
		if !found {
			fmt.Fprint(w, "<p class=\"empty-state\">مفيش نتائج مطابقة.</p>")
		}
		fmt.Fprint(w, "</main></body></html>")
	})(w, r)
}
