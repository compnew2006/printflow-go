package middleware

import (
	"html/template"
	"log"
	"net/http"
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
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Del("Content-Length")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = errorTemplate.Execute(w, struct{ Title, Message string }{title, message})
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

// ErrorPages replaces generic 403/404/500 plain-text responses with the
// generic Arabic error page. It delays the header until the first
// body write decides: any other status (including 200 SSE streams)
// passes through unbuffered from the first write on, with Flush
// delegated to the underlying writer.
func ErrorPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ew := &errorPageWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(ew, r)
		ew.finish()
	})
}

type errorPageWriter struct {
	http.ResponseWriter
	status  int
	decided bool // header sent (passthrough) or error page written
}

func (ew *errorPageWriter) WriteHeader(status int) {
	if ew.decided {
		return
	}
	ew.status = status
	// Non-error statuses go out immediately (redirects, SSE 200s).
	if _, generic := genericBodies[status]; !generic {
		ew.decided = true
		ew.ResponseWriter.WriteHeader(status)
	}
}

func (ew *errorPageWriter) Write(p []byte) (int, error) {
	if !ew.decided {
		ew.decided = true
		if genericBodies[ew.status][string(p)] {
			// Drop the plain-text framing headers http.Error set.
			h := ew.Header()
			h.Del("Content-Type")
			h.Del("X-Content-Type-Options")
			WriteErrorPage(ew.ResponseWriter, ew.status)
			return len(p), nil
		}
		ew.ResponseWriter.WriteHeader(ew.status)
	}
	return ew.ResponseWriter.Write(p)
}

// finish flushes a header-only response (handler wrote no body).
func (ew *errorPageWriter) finish() {
	if !ew.decided {
		ew.decided = true
		ew.ResponseWriter.WriteHeader(ew.status)
	}
}

// Flush delegates to the underlying writer once the response is
// passing through (SSE); before that there is nothing to flush.
func (ew *errorPageWriter) Flush() {
	if !ew.decided {
		ew.decided = true
		ew.ResponseWriter.WriteHeader(ew.status)
	}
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
