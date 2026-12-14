package middleware

import (
	"bytes"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"

	"printflow-go/internal/templates"
	"printflow-go/static"
)

// errorTemplate is the generic error page (Task 38). Parsed once; a
// malformed embedded template is a build-time bug, hence Must.
var errorTemplate = template.Must(template.New("error").Parse(templates.ErrorHTML))

// WriteErrorPage writes the generic Arabic error page for status
// (403, 404, or 500). The message is fixed per status: no error text,
// path, stack trace, or version is ever rendered. The 403 message
// deliberately covers both refusal reasons — a stale form (CSRF) and
// a missing permission — without saying which one fired, so identical
// refusals stay byte-identical and leak nothing about what exists.
func WriteErrorPage(w http.ResponseWriter, status int) {
	title, message := "حصلت مشكلة", "حصلت مشكلة عندنا — جرّب تاني بعد شوية، ولو فضلت كده كلّم الإدارة."
	switch status {
	case http.StatusNotFound:
		title, message = "الصفحة مش موجودة", "الصفحة اللي بتدور عليها مش موجودة — اتأكد من الرابط أو ارجع للوحة التحكم."
	case http.StatusForbidden:
		title, message = "مش مسموح لك", "الطلب ده مش مسموح — ممكن النموذج يكون قديم وانتهت صلاحيته، أو الصلاحية دي مش متاحة لحسابك. ارجع وحاول تاني، ولو فضلت كده كلّم الإدارة."
	}
	writeErrorCard(w, status, errorPageData{
		Title: title, Message: message,
		PrimaryHref: "/", PrimaryLabel: "ارجع للوحة التحكم",
		SecondaryHref: "/login", SecondaryLabel: "صفحة الدخول",
	})
}

type errorPageData struct {
	Title, Message                string
	PrimaryHref, PrimaryLabel     string
	SecondaryHref, SecondaryLabel string
}

func writeErrorCard(w http.ResponseWriter, status int, d errorPageData) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Del("Content-Length")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = errorTemplate.Execute(w, d)
}

// writeStyledMessage renders a handler's specific Arabic refusal as
// the styled error card (owner report 2026-12-14: tenant-only pages
// opened by the super-admin showed a bare black/plain screen). The
// message is the handler's own already-public text; actions point at
// the right place: tenant-only guards go to tenant management (create
// or open a shop), everything else back/home.
func writeStyledMessage(w http.ResponseWriter, r *http.Request, status int, message string) {
	title := "مش مسموح لك"
	switch status {
	case http.StatusNotFound:
		title = "الصفحة مش موجودة"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		title = "راجع البيانات"
	case http.StatusConflict:
		title = "الحالة اتغيرت"
	case http.StatusNotImplemented:
		title = "مش متاح هنا"
	case http.StatusMethodNotAllowed:
		title = "الطريقة دي مش متاحة"
		if message == "method not allowed" {
			message = "الرابط ده مش بيفتح كده — ارجع للوحة التحكم وادخل من هناك."
		}
	}
	d := errorPageData{Title: title, Message: message,
		PrimaryHref: "/", PrimaryLabel: "ارجع للوحة التحكم",
		SecondaryHref: "/login", SecondaryLabel: "صفحة الدخول"}
	if strings.Contains(message, "مالوش مطبعة") {
		d.Title = "دي صفحة مطبعة"
		d.Message = message + ". الحساب ده بيدير المطابع، ومالوش مطبعة خاصة بيه: اعمل مطبعة من إدارة المطابع، وبعدين سجّل خروج وادخل بمعرّف المطبعة وحساب الأدمن بتاعها."
		d.PrimaryHref, d.PrimaryLabel = "/admin/tenants", "إدارة المطابع"
		d.SecondaryHref, d.SecondaryLabel = "/", "لوحة التحكم"
	} else if back := sameOriginRefererPath(r); back != "" && back != r.URL.Path {
		d.PrimaryHref, d.PrimaryLabel = back, "ارجع للصفحة اللي كنت فيها"
		d.SecondaryHref, d.SecondaryLabel = "/", "لوحة التحكم"
	}
	writeErrorCard(w, status, d)
}

func sameOriginRefererPath(r *http.Request) string {
	ref := r.Referer()
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil || (u.Host != "" && u.Host != r.Host) {
		return ""
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return ""
	}
	return u.Path
}

// WriteForbiddenPage writes the shared Arabic 403 page: the one body
// every bare refusal (CSRF failure, missing permission, wrong tenant
// or branch) returns, with links home and to /login. Handlers with a
// specific Arabic 403 message keep theirs; this replaces only the
// generic refusal that used to be the bare English "forbidden".
func WriteForbiddenPage(w http.ResponseWriter) {
	WriteErrorPage(w, http.StatusForbidden)
}

// genericBodies are the exact plain-text bodies handlers and the mux
// use for generic failures. Only these are replaced by the error
// page; a handler's specific Arabic message (e.g. العميل غير موجود)
// passes through untouched, and identical generic refusals stay
// byte-identical to each other (no existence oracle). The 403 entry
// is defence in depth: every bare refusal already renders the Arabic
// page itself, so this only catches a future bare "forbidden" before
// it can reach a user.
var genericBodies = map[int]map[string]bool{
	http.StatusForbidden:           {"forbidden\n": true},
	http.StatusNotFound:            {"404 page not found\n": true, "not found\n": true},
	http.StatusInternalServerError: {"internal error\n": true},
}

// styledStatuses are refusal/validation statuses whose plain-text
// body becomes the styled Arabic error card for browser requests.
// Generic bodies keep the fixed generic page; a handler's specific
// Arabic message is preserved inside the card. Non-HTML clients and
// download/stream/fragment paths keep the plain body byte-for-byte.
var styledStatuses = map[int]bool{
	http.StatusBadRequest: true, http.StatusForbidden: true,
	http.StatusNotFound: true, http.StatusConflict: true,
	http.StatusUnprocessableEntity: true, http.StatusNotImplemented: true,
	http.StatusMethodNotAllowed: true,
}

func browserHTMLRequest(r *http.Request) bool {
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		return false
	}
	p := r.URL.Path
	for _, prefix := range []string{"/events", "/export/", "/static/"} {
		if strings.HasPrefix(p, prefix) {
			return false
		}
	}
	return !strings.HasSuffix(p, ".csv") && !strings.HasSuffix(p, "status-fragment") &&
		p != "/robots.txt" && p != "/favicon.ico"
}

// ErrorPages replaces plain-text error responses with the styled
// Arabic error page for browsers. It buffers only small candidate
// error bodies; any other status (including 200 SSE streams) passes
// through unbuffered from the first write on, with Flush delegated.
func ErrorPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ew := &errorPageWriter{ResponseWriter: w, r: r, status: http.StatusOK}
		next.ServeHTTP(ew, r)
		ew.finish()
	})
}

type errorPageWriter struct {
	http.ResponseWriter
	r       *http.Request
	status  int
	decided bool // header sent (passthrough) or error page written
	buf     bytes.Buffer
}

func (ew *errorPageWriter) candidate() bool {
	return styledStatuses[ew.status] && browserHTMLRequest(ew.r)
}

func (ew *errorPageWriter) WriteHeader(status int) {
	if ew.decided {
		return
	}
	ew.status = status
	// Buffer candidate statuses (generic replacement for every
	// client, styled specific messages for browsers); everything
	// else goes out immediately (redirects, SSE 200s).
	if _, generic := genericBodies[status]; !generic && !ew.candidate() {
		ew.decided = true
		ew.ResponseWriter.WriteHeader(status)
	}
}

func (ew *errorPageWriter) Write(p []byte) (int, error) {
	if ew.decided {
		return ew.ResponseWriter.Write(p)
	}
	if ew.buf.Len()+len(p) > 8192 {
		ew.flushPassthrough()
		return ew.ResponseWriter.Write(p)
	}
	return ew.buf.Write(p)
}

func (ew *errorPageWriter) flushPassthrough() {
	if ew.decided {
		return
	}
	ew.decided = true
	ew.ResponseWriter.WriteHeader(ew.status)
	if ew.buf.Len() > 0 {
		_, _ = ew.ResponseWriter.Write(ew.buf.Bytes())
		ew.buf.Reset()
	}
}

// finish decides a buffered candidate body, or flushes a
// header-only response.
func (ew *errorPageWriter) finish() {
	if ew.decided {
		return
	}
	body := ew.buf.String()
	if genericBodies[ew.status][body] {
		ew.decided = true
		h := ew.Header()
		h.Del("Content-Type")
		h.Del("X-Content-Type-Options")
		h.Del("Content-Length")
		WriteErrorPage(ew.ResponseWriter, ew.status)
		return
	}
	if ew.candidate() && strings.TrimSpace(body) != "" &&
		!strings.HasPrefix(strings.TrimSpace(body), "<") {
		ew.decided = true
		h := ew.Header()
		h.Del("Content-Type")
		h.Del("X-Content-Type-Options")
		h.Del("Content-Length")
		writeStyledMessage(ew.ResponseWriter, ew.r, ew.status, strings.TrimSpace(body))
		return
	}
	ew.flushPassthrough()
}

// Flush delegates to the underlying writer once the response is
// passing through (SSE); before that there is nothing to flush.
func (ew *errorPageWriter) Flush() {
	ew.flushPassthrough()
	if f, ok := ew.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (ew *errorPageWriter) Unwrap() http.ResponseWriter { return ew.ResponseWriter }

// Recover turns a handler panic into the generic 500 page. The panic
// value and stack go to the server log only — never to the client.
// If the response already started, it is left as-is (truncated)
// rather than appending an error page to a partial body.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &recoverWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				path := r.URL.Path
				if strings.HasPrefix(path, "/p/") {
					// Portal URLs carry the customer's credential
					// (Task F1): never write it to the server log.
					path = "/p/[redacted]"
				}
				log.Printf("panic serving %s %s: %v\n%s", r.Method, path, rec, debug.Stack())
				if !rw.wrote {
					WriteErrorPage(w, http.StatusInternalServerError)
				}
			}
		}()
		next.ServeHTTP(rw, r)
	})
}

type recoverWriter struct {
	http.ResponseWriter
	wrote bool
}

func (rw *recoverWriter) WriteHeader(status int) {
	rw.wrote = true
	rw.ResponseWriter.WriteHeader(status)
}

func (rw *recoverWriter) Write(p []byte) (int, error) {
	rw.wrote = true
	return rw.ResponseWriter.Write(p)
}

func (rw *recoverWriter) Flush() {
	rw.wrote = true
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (rw *recoverWriter) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

// Robots serves /robots.txt: default deny (the embedded
// static/robots.txt); allow=true (PRINTFLOW_ROBOTS_ALLOW, for a
// public marketing site) opens crawling.
func Robots(allow bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if allow {
			_, _ = w.Write([]byte("User-agent: *\nAllow: /\n"))
			return
		}
		_, _ = w.Write([]byte(static.RobotsTXT))
	})
}
