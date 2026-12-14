package handler

import (
	"fmt"
	"html"
	"net/http"
	"strings"
)

// GlobalSearch: customers, invoices, products and screens.
func (s *Server) GlobalSearch(w http.ResponseWriter, r *http.Request) {
	s.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, sqldb, ok := s.pageStore(w, r, "البحث للمطبعات بس")
		_ = st
		if !ok {
			return
		}
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!DOCTYPE html><html lang=\"ar\" dir=\"rtl\"><head><meta charset=\"utf-8\"><title>بحث — PrintFlow</title><link rel=\"stylesheet\" href=\"/static/style.css\"></head><body><main class=\"page\"><h1>نتائج البحث عن «%s»</h1>", html.EscapeString(q))
		if q == "" {
			fmt.Fprint(w, "<p class=\"empty-state\">اكتب اسم عميل أو رقم فاتورة أو منتج أو شاشة.</p></main></body></html>")
			return
		}
		like := "%" + q + "%"
		sections := []struct{ title, query, href string }{
			{"العملاء", "SELECT name,public_id FROM customers WHERE name LIKE ? OR phone LIKE ? LIMIT 20", "/customers/"},
			{"الفواتير", "SELECT COALESCE(number,public_id),public_id FROM invoices WHERE number LIKE ? OR public_id LIKE ? LIMIT 20", "/invoices/"},
			{"المنتجات", "SELECT name,'' FROM pos_products WHERE name LIKE ? OR name LIKE ? LIMIT 20", "/pos"},
			{"الورق والخامات", "SELECT name,'' FROM papers WHERE name LIKE ? OR name LIKE ? LIMIT 20", "/catalog/papers"},
		}
		found := false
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
			if len(items) > 0 {
				found = true
				fmt.Fprintf(w, "<section class=\"card\"><h2>%s</h2><ul>%s</ul></section>", sec.title, strings.Join(items, ""))
			}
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
		if len(screens) > 0 {
			found = true
			fmt.Fprintf(w, "<section class=\"card\"><h2>الشاشات</h2><ul>%s</ul></section>", strings.Join(screens, ""))
		}
		if !found {
			fmt.Fprint(w, "<p class=\"empty-state\">مفيش نتائج مطابقة.</p>")
		}
		fmt.Fprint(w, "</main></body></html>")
	})(w, r)
}
