// Package upload is the core of upload handling (Task 34): extension
// allowlist + magic-byte verification, SVG sanitising, and safe storage
// under a random name outside the web root.
//
// Security rules (design P0-8, as amended by the multi-tenant delta):
//   - Allowlist only: .svg, .pdf, .ai, .jpg, .jpeg, .png. The filename
//     is never trusted for anything except this extension check; the
//     stored name is random and the content must match the extension's
//     magic bytes, so a renamed executable or script is rejected.
//   - .ai (Adobe Illustrator) files are PDF-based and start with %PDF;
//     they are validated exactly like PDFs.
//   - SVG is XML, so its "magic" is the root element: after an optional
//     BOM, whitespace, XML declaration, comments, processing
//     instructions and a bare DOCTYPE, the first element must be
//     <svg>. Illustrator and CorelDRAW exports carry a bare DOCTYPE
//     (<!DOCTYPE svg PUBLIC ...>), so that form is accepted; a DOCTYPE
//     with an internal subset ([...], where ENTITY definitions live)
//     is rejected — that is the entity-expansion / XXE surface, and no
//     die-cut export needs it. For .svg the caller MUST also run
//     SanitizeSVG before Store: Validate only checks the root element.
//   - SanitizeSVG REJECTS a dangerous SVG instead of stripping the bad
//     parts. Die-cut files are machine-generated; a <script>, an on*=
//     handler or a javascript: href in one is hostile or broken, and
//     silently rewriting a customer's cut file could change the cut.
//     Rejection tells the user to re-export a clean file.
//   - Store writes under the caller-supplied per-tenant uploads
//     directory (data/tenants/<slug>/uploads/, outside the web root)
//     with a random 16-byte hex name, directory 0700, file 0600,
//     O_EXCL so an existing file is never overwritten.
//
// Size and quota limits are NOT decided here: the HTTP layer (Task 35)
// passes the tenant's max file size as maxBytes to Validate and checks
// the tenant storage quota via internal/limits (CheckFileSize /
// CheckStorage, real bytes on disk) before calling Store.
//
// Every refusal is an UploadError whose message is Egyptian Arabic for
// the user, mirroring internal/limits' LimitError pattern: handlers map
// IsUploadError(err) to 422 with the message, anything else to 500.
package upload

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Sentinel kinds for upload refusals. Every refusal also matches
// ErrInvalidUpload, so callers can classify broadly with
// IsUploadError / errors.Is(err, ErrInvalidUpload) or narrowly with
// errors.Is against a specific kind — never by matching Arabic text.
var (
	ErrInvalidUpload   = errors.New("invalid upload")
	ErrUnsupportedType = errors.New("unsupported file type")
	ErrTypeMismatch    = errors.New("file content does not match its type")
	ErrEmptyFile       = errors.New("empty file")
	ErrTooLarge        = errors.New("file too large")
	ErrUnsafeSVG       = errors.New("unsafe SVG")
)

// UploadError is an upload refusal: Error() is the Egyptian Arabic
// message shown to the user; errors.Is matches ErrInvalidUpload and
// the specific kind sentinel.
type UploadError struct {
	kind    error
	message string
}

func (e *UploadError) Error() string { return e.message }

func (e *UploadError) Is(target error) bool {
	return target == ErrInvalidUpload || target == e.kind
}

func newUploadError(kind error, format string, args ...any) error {
	return &UploadError{kind: kind, message: fmt.Sprintf(format, args...)}
}

// IsUploadError reports whether err is an upload refusal (422 with its
// Arabic message), as opposed to an internal failure (500).
func IsUploadError(err error) bool {
	return errors.Is(err, ErrInvalidUpload)
}

// allowedExts is the extension allowlist, normalised to lowercase with
// the leading dot.
var allowedExts = map[string]bool{
	".svg":  true,
	".pdf":  true,
	".ai":   true,
	".jpg":  true,
	".jpeg": true,
	".png":  true,
}

// normalizeExt lowercases ext, ensures the leading dot, and reports
// whether it is on the allowlist. Anything containing a path separator
// or other characters simply is not on the list and is rejected.
func normalizeExt(ext string) (string, bool) {
	ext = strings.ToLower(ext)
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return ext, allowedExts[ext]
}

// ContentType returns the MIME type to serve a stored file with. The
// serving handler must still send Content-Disposition: attachment and
// X-Content-Type-Options: nosniff (Task 35); .ai is PDF-based, so it
// is served as application/pdf. Unknown extensions get the inert
// application/octet-stream.
func ContentType(ext string) string {
	ext, ok := normalizeExt(ext)
	if !ok {
		return "application/octet-stream"
	}
	switch ext {
	case ".svg":
		return "image/svg+xml"
	case ".pdf", ".ai":
		return "application/pdf"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	}
	return "application/octet-stream"
}

// Validate checks an uploaded file: the filename's extension must be
// on the allowlist (case-insensitive), the content must be non-empty,
// at most maxBytes, and its magic bytes must match the extension. It
// returns the normalised extension (lowercase, with dot) to pass to
// Store.
//
// Validate reads at most maxBytes+1 bytes from r, so a hostile or
// broken client cannot make it buffer unboundedly; the extra byte is
// how oversize is detected. Because Validate consumes r, callers that
// also need the bytes (for SanitizeSVG and Store) should buffer the
// upload with their own bounded read first and then call ValidateBytes
// — or pass a bytes.Reader over the buffered data to Validate.
func Validate(r io.Reader, filename string, maxBytes int64) (string, error) {
	ext, ok := normalizeExt(filepath.Ext(filename))
	if !ok {
		return "", unsupportedTypeError()
	}
	if maxBytes < 0 {
		return "", fmt.Errorf("upload: negative maxBytes %d", maxBytes)
	}
	limit := maxBytes + 1
	if maxBytes == math.MaxInt64 {
		limit = math.MaxInt64
	}
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return "", fmt.Errorf("upload: read upload: %w", err)
	}
	return validateData(data, ext, maxBytes)
}

// ValidateBytes is Validate over already-buffered data — the shape the
// HTTP layer wants after its own bounded read of the multipart part.
func ValidateBytes(data []byte, filename string, maxBytes int64) (string, error) {
	ext, ok := normalizeExt(filepath.Ext(filename))
	if !ok {
		return "", unsupportedTypeError()
	}
	if maxBytes < 0 {
		return "", fmt.Errorf("upload: negative maxBytes %d", maxBytes)
	}
	return validateData(data, ext, maxBytes)
}

func unsupportedTypeError() error {
	return newUploadError(ErrUnsupportedType,
		"نوع الملف ده مش مسموح — المسموح: SVG أو PDF أو AI أو JPG أو PNG")
}

func validateData(data []byte, ext string, maxBytes int64) (string, error) {
	if len(data) == 0 {
		return "", newUploadError(ErrEmptyFile,
			"الملف فاضي — اختار ملف فيه محتوى وحاول تاني")
	}
	if int64(len(data)) > maxBytes {
		return "", newUploadError(ErrTooLarge,
			"حجم الملف أكبر من الحد الأقصى المسموح — صغّر الملف وحاول تاني")
	}
	if !magicMatches(data, ext) {
		return "", newUploadError(ErrTypeMismatch,
			"محتوى الملف مش مطابق لنوعه — اتأكد إن الملف سليم ومش متغيّر اسمه وحاول تاني")
	}
	return ext, nil
}

// magicMatches verifies the content signature for ext. The filename
// has already been reduced to an allowlisted extension; this is the
// check that stops a renamed script or executable.
func magicMatches(data []byte, ext string) bool {
	switch ext {
	case ".pdf", ".ai":
		// .ai files are PDF-based: same %PDF header.
		return bytes.HasPrefix(data, []byte("%PDF"))
	case ".jpg", ".jpeg":
		return len(data) >= 2 && data[0] == 0xFF && data[1] == 0xD8
	case ".png":
		return bytes.HasPrefix(data, []byte{0x89, 0x50, 0x4E, 0x47})
	case ".svg":
		return svgRootIsSVG(data)
	}
	return false
}

// svgRootIsSVG reports whether the first element in data is <svg>,
// allowing a UTF-8 BOM, whitespace, an XML declaration, comments,
// processing instructions and a bare DOCTYPE before it (real die-cut
// exports carry all of those). A DOCTYPE with an internal subset is
// not allowed: the subset is where ENTITY definitions live, i.e. the
// XXE / entity-expansion surface. XML is case-sensitive, so the root
// must be exactly lowercase "svg" followed by whitespace, '>' or '/'
// — <svgfoo> is not an SVG.
func svgRootIsSVG(data []byte) bool {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	for {
		data = bytes.TrimLeft(data, " \t\r\n")
		switch {
		case bytes.HasPrefix(data, []byte("<?")):
			end := bytes.Index(data, []byte("?>"))
			if end < 0 {
				return false
			}
			data = data[end+2:]
		case bytes.HasPrefix(data, []byte("<!--")):
			end := bytes.Index(data, []byte("-->"))
			if end < 0 {
				return false
			}
			data = data[end+3:]
		case bytes.HasPrefix(data, []byte("<!DOCTYPE")):
			end := bytes.IndexByte(data, '>')
			if end < 0 || bytes.IndexByte(data[:end], '[') >= 0 {
				return false // internal subset: ENTITY definitions
			}
			data = data[end+1:]
		default:
			if !bytes.HasPrefix(data, []byte("<svg")) || len(data) < 5 {
				return false
			}
			switch data[4] {
			case ' ', '\t', '\r', '\n', '>', '/':
				return true
			}
			return false
		}
	}
}

// dangerousElements are element names (lowercased local name) that must
// never appear in an uploaded SVG: script execution, embedded foreign
// content, and form/object embedding. Die-cut files never contain
// them; their presence means the file is hostile or broken.
var dangerousElements = map[string]bool{
	"script":        true,
	"foreignobject": true,
	"iframe":        true,
	"object":        true,
	"embed":         true,
	"form":          true,
	"base":          true,
	"meta":          true,
	"link":          true,
}

// hrefLikeAttrs are attributes whose value is a URL a browser would
// navigate to or load; a javascript:/vbscript:/data:text/html value in
// any of them is script execution when the SVG is rendered.
var hrefLikeAttrs = map[string]bool{
	"href":       true, // includes xlink:href (local name)
	"src":        true,
	"action":     true,
	"formaction": true,
	"data":       true,
	"poster":     true,
	"background": true,
	"cite":       true,
	"longdesc":   true,
}

// SanitizeSVG parses data as XML and REJECTS it (returns an
// ErrUnsafeSVG UploadError) if it contains anything script-capable:
// <script>, <foreignObject>, <iframe> and other embedding elements,
// on*= event-handler attributes, javascript:/vbscript: or
// data:text/html / data:image/svg+xml URLs in href-like attributes
// (including entity-encoded or whitespace-padded forms — the XML
// parser decodes entities before we see the value), SMIL animation of
// href to a script URL, a DOCTYPE with an internal subset, or an
// xml-stylesheet processing
// instruction. Malformed XML and a non-<svg> root are also rejected:
// fail closed.
//
// Rejection instead of stripping is deliberate (see package doc). A
// clean SVG is returned unchanged, byte for byte.
func SanitizeSVG(data []byte) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, newUploadError(ErrEmptyFile,
			"الملف فاضي — اختار ملف فيه محتوى وحاول تاني")
	}
	if !svgRootIsSVG(data) {
		return nil, unsafeSVGError()
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})))
	// Die-cut exports occasionally declare a legacy encoding. The XML
	// structure we inspect is ASCII, so pass those bytes through
	// unchanged instead of rejecting the file; any other declared
	// encoding fails closed.
	// Designer exports use HTML-style named entities (&nbsp;, &copy;)
	// that strict XML would reject as undefined. Predefine the common
	// typographic ones with fixed single-rune values we choose, so a
	// clean file parses; an entity can never expand to markup or a
	// script scheme this way.
	dec.Entity = commonEntities
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "utf-8", "us-ascii", "iso-8859-1", "windows-1252":
			return input, nil
		}
		return nil, fmt.Errorf("unsupported charset %q", charset)
	}

	rootSeen := false
	inStyle := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Malformed XML: not a well-formed die-cut SVG. Reject
			// rather than guess how a browser would repair it.
			return nil, unsafeSVGError()
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if !rootSeen {
				rootSeen = true
				if t.Name.Local != "svg" {
					return nil, unsafeSVGError()
				}
			}
			if dangerousElements[name] {
				return nil, unsafeSVGError()
			}
			if name == "style" {
				inStyle++
			}
			if err := checkAttrs(name, t.Attr); err != nil {
				return nil, err
			}
		case xml.EndElement:
			if strings.ToLower(t.Name.Local) == "style" && inStyle > 0 {
				inStyle--
			}
		case xml.CharData:
			if inStyle > 0 {
				css := strings.ToLower(string(t))
				if strings.Contains(css, "@import") ||
					strings.Contains(css, "javascript:") ||
					strings.Contains(css, "expression(") {
					return nil, unsafeSVGError()
				}
			}
		case xml.ProcInst:
			// xml-stylesheet can pull an external XSLT; the plain
			// <?xml ...?> declaration is fine.
			if strings.EqualFold(t.Target, "xml-stylesheet") {
				return nil, unsafeSVGError()
			}
		case xml.Directive:
			// A bare DOCTYPE (Illustrator/CorelDRAW exports) is fine;
			// an internal subset or ENTITY definition is the
			// entity-expansion / XXE surface and is rejected.
			d := strings.ToUpper(string(t))
			if strings.Contains(d, "[") || strings.Contains(d, "ENTITY") {
				return nil, unsafeSVGError()
			}
		}
	}
	if !rootSeen {
		return nil, unsafeSVGError()
	}
	return data, nil
}

// commonEntities are the HTML-style named entities designer tools emit
// in SVG text, mapped to fixed values for the XML parser (see
// SanitizeSVG). Deliberately a small typographic set, not the full
// HTML table.
var commonEntities = map[string]string{
	"nbsp": "\u00a0", "copy": "\u00a9", "reg": "\u00ae", "trade": "\u2122",
	"deg": "\u00b0", "plusmn": "\u00b1", "times": "\u00d7", "divide": "\u00f7",
	"micro": "\u00b5", "para": "\u00b6", "middot": "\u00b7", "bull": "\u2022",
	"hellip": "\u2026", "mdash": "\u2014", "ndash": "\u2013",
	"lsquo": "\u2018", "rsquo": "\u2019", "ldquo": "\u201c", "rdquo": "\u201d",
	"laquo": "\u00ab", "raquo": "\u00bb", "euro": "\u20ac", "pound": "\u00a3",
	"yen": "\u00a5", "cent": "\u00a2", "sect": "\u00a7", "dagger": "\u2020",
	"Dagger": "\u2021", "permil": "\u2030", "prime": "\u2032", "Prime": "\u2033",
	"iexcl": "\u00a1", "iquest": "\u00bf", "szlig": "\u00df",
	"agrave": "\u00e0", "aacute": "\u00e1", "egrave": "\u00e8", "eacute": "\u00e9",
	"ccedil": "\u00e7", "ntilde": "\u00f1", "ouml": "\u00f6", "uuml": "\u00fc",
	"Agrave": "\u00c0", "Aacute": "\u00c1", "Egrave": "\u00c8", "Eacute": "\u00c9",
	"Ccedil": "\u00c7", "Ntilde": "\u00d1", "Ouml": "\u00d6", "Uuml": "\u00dc",
}

func unsafeSVGError() error {
	return newUploadError(ErrUnsafeSVG,
		"ملف الـ SVG ده فيه محتوى غير آمن (سكربت أو روابط تنفيذية) — صدّره من جديد ملف قص نضيف وحاول تاني")
}

// checkAttrs inspects one element's attributes for event handlers and
// script URLs. Attribute local names are used, so xlink:href is seen
// as "href" whatever prefix or namespace the file declares.
func checkAttrs(element string, attrs []xml.Attr) error {
	// SMIL: <animate attributeName="href" values="javascript:...">
	// rewrites the href at render time, so the target attribute and
	// the animated values have to be checked together.
	animatesHref := false
	if element == "animate" || element == "set" || element == "animatetransform" {
		for _, a := range attrs {
			if strings.EqualFold(a.Name.Local, "attributeName") {
				target := strings.ToLower(strings.TrimSpace(a.Value))
				if target == "href" || target == "xlink:href" {
					animatesHref = true
				}
			}
		}
	}
	for _, a := range attrs {
		name := strings.ToLower(a.Name.Local)
		if len(name) > 2 && strings.HasPrefix(name, "on") && isAllLetters(name[2:]) {
			return unsafeSVGError()
		}
		if hrefLikeAttrs[name] && isScriptURL(a.Value) {
			return unsafeSVGError()
		}
		if name == "style" {
			// Broader than isScriptURL: url( javascript:...) with
			// spacing, and the old IE expression() vector.
			v := strings.ToLower(a.Value)
			if strings.Contains(v, "javascript:") ||
				strings.Contains(v, "vbscript:") ||
				strings.Contains(v, "expression(") {
				return unsafeSVGError()
			}
		}
		if animatesHref {
			switch name {
			case "values", "to", "from", "by":
				for _, v := range strings.Split(a.Value, ";") {
					if isScriptURL(v) {
						return unsafeSVGError()
					}
				}
			}
		}
	}
	return nil
}

func isAllLetters(s string) bool {
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return len(s) > 0
}

// isScriptURL reports whether a URL attribute value is script-capable
// once a browser normalises it: leading whitespace/control characters
// are ignored and tab/newline characters inside the scheme are
// stripped by URL parsing, so "  java\tscript:..." still executes.
// Entity encoding is already undone by the XML parser. Embedded
// raster images (data:image/png etc.) are legitimate in die-cut
// files; data:text/html and data:image/svg+xml can carry script and
// are rejected.
func isScriptURL(value string) bool {
	v := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, value)
	v = strings.ToLower(strings.TrimLeft(v, " \x00\x01\x02\x03\x04\x05\x06\x07\x08\x0b\x0c\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f"))
	switch {
	case strings.HasPrefix(v, "javascript:"),
		strings.HasPrefix(v, "vbscript:"),
		strings.HasPrefix(v, "data:text/html"),
		strings.HasPrefix(v, "data:image/svg+xml"):
		return true
	}
	// style="fill:url(javascript:...)" and friends.
	return strings.Contains(v, "url(javascript:") ||
		strings.Contains(v, "url(vbscript:")
}

// Store writes data under dir with a random 16-byte hex name plus ext
// and returns the stored name only (never a path, never anything
// derived from the user's filename). dir is the caller's per-tenant
// uploads directory, outside the web root; it is created 0700 if
// missing and tightened to 0700 if it exists with wider permissions.
// The file is created 0600 with O_EXCL, so an existing file is never
// overwritten; a name collision retries with a fresh random name.
//
// ext is re-validated against the allowlist (defense in depth: Store
// does not trust that Validate ran), with or without the leading dot,
// case-insensitive. Empty data and an empty dir are rejected. On a
// write failure the partial file is removed.
func Store(dir string, data []byte, ext string) (string, error) {
	ext, ok := normalizeExt(ext)
	if !ok {
		return "", unsupportedTypeError()
	}
	if len(data) == 0 {
		return "", newUploadError(ErrEmptyFile,
			"الملف فاضي — اختار ملف فيه محتوى وحاول تاني")
	}
	if dir == "" {
		return "", fmt.Errorf("upload: empty storage directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("upload: create storage directory: %w", err)
	}
	if info, err := os.Stat(dir); err == nil && info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", fmt.Errorf("upload: tighten storage directory permissions: %w", err)
		}
	}

	for attempt := 0; attempt < 5; attempt++ {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", fmt.Errorf("upload: random name: %w", err)
		}
		name := hex.EncodeToString(raw[:]) + ext
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("upload: create stored file: %w", err)
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			os.Remove(path)
			return "", fmt.Errorf("upload: write stored file: %w", err)
		}
		if err := f.Sync(); err != nil {
			f.Close()
			os.Remove(path)
			return "", fmt.Errorf("upload: sync stored file: %w", err)
		}
		if err := f.Close(); err != nil {
			os.Remove(path)
			return "", fmt.Errorf("upload: close stored file: %w", err)
		}
		return name, nil
	}
	return "", fmt.Errorf("upload: could not allocate a unique stored name")
}
