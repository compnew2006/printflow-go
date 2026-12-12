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
//   - External references are rejected too. Deviation note: external
//     http(s) hrefs were originally allowed byte-for-byte on the theory
//     that authenticated attachment download + nosniff + never inlining
//     made them inert. That protects our origin, not the person who
//     downloads the file: opened in a viewer or editor, the SVG fetches
//     its external hrefs, CSS url(...) targets and @imports — tracking
//     beacons and content that can change after upload. So the only
//     references allowed are internal #fragment refs and embedded
//     data:image/png|jpeg|gif rasters. A linked-raster Illustrator
//     export (image href="photo.jpg") is therefore rejected, with an
//     Arabic message telling the user to embed the images (Embed) and
//     re-export. Namespace URIs (xmlns="http://www.w3.org/2000/svg")
//     are identifiers, not fetched references, and stay allowed, as
//     does a URL mentioned in <text>. A bare DOCTYPE's external DTD
//     identifier is allowlisted to W3C SVG DTDs (http(s) on
//     www.w3.org / w3.org under a /DTD/ path ending .dtd — the
//     Illustrator/CorelDRAW form); any other SYSTEM/PUBLIC target is
//     rejected, so a DTD-loading XML tool cannot be beaconed to an
//     arbitrary host. Accepted residual, deliberately: a standalone
//     <param> (inert — its only parents, <object> and <applet>, are
//     banned elements) and processing instructions other than
//     xml-stylesheet / xml-model (both rejected; no die-cut export
//     needs a PI that names an external resource).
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
	"net/url"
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
	"applet":        true,
	"form":          true,
	"base":          true,
	"meta":          true,
	"link":          true,
}

// hrefLikeAttrs are attributes whose value is a URL a browser or
// editor would navigate to or load (<image>, <use>, <feImage>, <a>,
// <mpath>, <cursor>, gradients, ... all reach their target through
// one of these, xlink:href included via its local name). Every value
// must be an internal #fragment or an embedded raster — see checkRef.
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
	"manifest":   true,
	"codebase":   true,
	"classid":    true,
	"archive":    true,
	"usemap":     true,
	"profile":    true,
	"icon":       true,
	"dynsrc":     true,
	"lowsrc":     true,
	// xml:base (local name "base") rebases even #fragment refs onto
	// an external document, so it is held to the same policy.
	"base": true,
}

// listURLAttrs hold a list of URLs (srcset candidates, ping targets)
// rather than one reference; parsing the list safely around data:
// URIs (which contain commas) is not worth it for die-cut files, so
// any non-empty value is rejected outright.
var listURLAttrs = map[string]bool{
	"srcset":      true,
	"imagesrcset": true,
	"ping":        true,
}

// SanitizeSVG parses data as XML and REJECTS it (returns an
// ErrUnsafeSVG UploadError) if it contains anything script-capable
// or any external reference: <script>, <foreignObject>, <iframe> and
// other embedding elements, on*= event-handler attributes,
// javascript:/vbscript: or data:text/html / data:image/svg+xml URLs,
// http:/https:/file:/ftp:/protocol-relative/relative-file references
// in href-like attributes (including entity-encoded, tab-split or
// whitespace-padded forms — the XML parser decodes entities before
// we see the value), CSS @import, image-set(...), image("...") or
// url(...) to anything but a #fragment / embedded raster in <style>
// or a style/presentation attribute, SMIL animation of an href-like
// or list-URL (srcset/imagesrcset/ping) attribute to an external
// value or of any attribute to a fetching CSS value, a DOCTYPE with
// an internal subset or a non-W3C external DTD identifier, or an
// xml-stylesheet / xml-model processing instruction. Malformed XML
// and a non-<svg> root are also rejected: fail closed. See the
// package doc for why external references are rejected even though
// downloads are attachments.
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
	// A <style> element's text is accumulated whole before it is
	// checked: the decoder may split CharData at entities, comments
	// or CDATA boundaries, and "@imp" + "ort ..." must not slip past
	// a per-token substring check.
	var styleText strings.Builder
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
				if inStyle == 0 {
					styleText.Reset()
				}
				inStyle++
			}
			if err := checkAttrs(name, t.Attr); err != nil {
				return nil, err
			}
		case xml.EndElement:
			if strings.ToLower(t.Name.Local) == "style" && inStyle > 0 {
				inStyle--
				if inStyle == 0 {
					if err := checkCSS(styleText.String()); err != nil {
						return nil, err
					}
					styleText.Reset()
				}
			}
		case xml.CharData:
			if inStyle > 0 {
				styleText.Write(t)
			}
		case xml.ProcInst:
			// xml-stylesheet can pull an external XSLT and
			// xml-model an external schema (some XML editors fetch
			// it); the plain <?xml ...?> declaration is fine.
			if strings.EqualFold(t.Target, "xml-stylesheet") ||
				strings.EqualFold(t.Target, "xml-model") {
				return nil, unsafeSVGError()
			}
		case xml.Directive:
			if err := checkDirective(string(t)); err != nil {
				return nil, err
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

// externalSVGError is the refusal for an external (or unsupported
// embedded) reference. The message names the actual fix for the
// common case — a linked-raster Illustrator export — instead of a
// generic "unsafe" the user cannot act on.
func externalSVGError() error {
	return newUploadError(ErrUnsafeSVG,
		"ملف الـ SVG ده فيه صور أو روابط خارجية مربوطة من برّه الملف أو محتوى مضمّن غير مدعوم — ضمّن الصور جوه الملف نفسه بصيغة PNG أو JPG أو GIF (Embed) وصدّره من جديد وحاول تاني")
}

// checkDirective inspects an XML directive (the content of <!...>).
// The only legitimate one in a die-cut SVG is a bare DOCTYPE
// (Illustrator/CorelDRAW exports): no internal subset ([...], where
// ENTITY definitions live — the entity-expansion / XXE surface),
// and an external DTD identifier, if present, allowlisted to a W3C
// SVG DTD (see isW3CDTD) so a DTD-loading XML tool cannot be
// beaconed to an arbitrary host. A DOCTYPE with no external
// identifier (<!DOCTYPE svg>) is fine. Anything else — a subset, an
// ENTITY, a non-DOCTYPE directive, a malformed identifier list —
// is rejected: fail closed.
func checkDirective(d string) error {
	if strings.Contains(d, "[") {
		return unsafeSVGError() // internal subset: ENTITY definitions
	}
	rest := strings.TrimSpace(d)
	if len(rest) < len("DOCTYPE") || !strings.EqualFold(rest[:len("DOCTYPE")], "DOCTYPE") {
		return unsafeSVGError()
	}
	rest = rest[len("DOCTYPE"):]
	// Root element name.
	rest = strings.TrimLeft(rest, " \t\r\n")
	if i := strings.IndexAny(rest, " \t\r\n"); i >= 0 {
		rest = rest[i:]
	} else {
		rest = ""
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	if rest == "" {
		return nil // bare <!DOCTYPE svg>
	}
	// External identifier keyword.
	i := strings.IndexAny(rest, " \t\r\n")
	if i < 0 {
		return unsafeSVGError()
	}
	keyword := strings.ToUpper(rest[:i])
	rest = rest[i:]
	var wantQuoted int
	switch keyword {
	case "SYSTEM":
		wantQuoted = 1
	case "PUBLIC":
		wantQuoted = 2
	default:
		return unsafeSVGError()
	}
	// What follows must be exactly the quoted identifier(s):
	// SYSTEM "systemId" or PUBLIC "publicId" "systemId", single or
	// double quotes, nothing else.
	var quoted []string
	for {
		rest = strings.TrimLeft(rest, " \t\r\n")
		if rest == "" {
			break
		}
		q := rest[0]
		if q != '"' && q != '\'' {
			return unsafeSVGError()
		}
		end := strings.IndexByte(rest[1:], q)
		if end < 0 {
			return unsafeSVGError()
		}
		quoted = append(quoted, rest[1:1+end])
		rest = rest[1+end+1:]
	}
	if len(quoted) != wantQuoted {
		return unsafeSVGError()
	}
	if !isW3CDTD(quoted[len(quoted)-1]) {
		return unsafeSVGError()
	}
	return nil
}

// isW3CDTD reports whether systemID is a W3C-hosted DTD: http(s) on
// www.w3.org or w3.org, no userinfo/port/query/fragment, path under
// a /DTD/ directory ending .dtd. That covers the identifiers real
// exports carry (…/Graphics/SVG/1.1/DTD/svg11.dtd, the 1.0
// REC-SVG-20010904 DTD, the Tiny/Basic variants, http or https)
// while an arbitrary host — the beacon — never passes. A relative
// system identifier is rejected too: it would resolve against
// wherever the downloaded file sits.
func isW3CDTD(systemID string) bool {
	u, err := url.Parse(systemID)
	if err != nil || u.User != nil || u.Port() != "" ||
		u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "www.w3.org", "w3.org":
	default:
		return false
	}
	return strings.Contains(u.Path, "/DTD/") &&
		strings.HasSuffix(strings.ToLower(u.Path), ".dtd")
}

// checkAttrs inspects one element's attributes for event handlers,
// external/script references and CSS fetches. Attribute local names
// are used, so xlink:href is seen as "href" whatever prefix or
// namespace the file declares.
func checkAttrs(element string, attrs []xml.Attr) error {
	// SMIL: <animate attributeName="href" values="https://...">
	// rewrites the href at render time, so the target attribute and
	// the animated values have to be checked together — against the
	// full external-reference policy, not only script URLs. The
	// list-URL targets (srcset/imagesrcset/ping) are held to the
	// same outright rejection as written directly, and every
	// animated value runs through checkCSS whatever the target:
	// style, background-image, cursor, list-style-image and friends
	// fetch through image-set(...)/image("...") string forms that
	// carry no url(...) for the attribute trigger below to see.
	animatesRef := false
	animatesList := false
	isSMIL := false
	switch element {
	case "animate", "set", "animatetransform", "animatemotion", "animatecolor":
		isSMIL = true
		for _, a := range attrs {
			if strings.EqualFold(a.Name.Local, "attributeName") {
				target := strings.ToLower(strings.TrimSpace(a.Value))
				if i := strings.LastIndex(target, ":"); i >= 0 {
					target = target[i+1:] // xlink:href -> href
				}
				if hrefLikeAttrs[target] {
					animatesRef = true
				}
				if listURLAttrs[target] {
					animatesList = true
				}
			}
		}
	}
	for _, a := range attrs {
		name := strings.ToLower(a.Name.Local)
		if len(name) > 2 && strings.HasPrefix(name, "on") && isAllLetters(name[2:]) {
			return unsafeSVGError()
		}
		if listURLAttrs[name] && strings.TrimSpace(a.Value) != "" {
			return externalSVGError()
		}
		if hrefLikeAttrs[name] {
			if err := checkRef(a.Value); err != nil {
				return err
			}
		}
		animatedValue := isSMIL &&
			(name == "values" || name == "to" || name == "from" || name == "by")
		if name == "style" || animatedValue {
			if err := checkCSS(a.Value); err != nil {
				return err
			}
		} else if !hrefLikeAttrs[name] && cssTrigger(a.Value) {
			// Presentation attributes and friends: fill="url(...)",
			// clip-path, mask, filter, marker-*. A fetching CSS
			// form anywhere in an attribute value must point
			// inside the file. href-like attributes are exempt
			// from the trigger: checkRef already governs the whole
			// value as a single reference.
			if err := checkCSS(a.Value); err != nil {
				return err
			}
		}
		if animatesRef || animatesList {
			switch name {
			case "values":
				for _, v := range strings.Split(a.Value, ";") {
					if animatesList && strings.TrimSpace(v) != "" {
						return externalSVGError()
					}
					if animatesRef {
						if err := checkRef(v); err != nil {
							return err
						}
					}
				}
			case "to", "from", "by":
				if animatesList && strings.TrimSpace(a.Value) != "" {
					return externalSVGError()
				}
				if animatesRef {
					if err := checkRef(a.Value); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// checkRef applies the reference policy to one URL value: allowed is
// an empty value, an internal #fragment, or an embedded
// data:image/png|jpeg|gif raster. Everything else — http:, https:,
// file:, ftp:, any other scheme, protocol-relative //host, a
// relative or absolute file path, an unsupported data: type — is an
// external reference and rejected; script-capable values
// (javascript:, vbscript:, data:text/html, data:image/svg+xml) get
// the unsafe refusal instead. Normalisation mirrors a browser's URL
// parsing: tab/newline characters inside the value are stripped and
// leading/trailing whitespace and control characters ignored, so
// "  ht<TAB>tps://..." and entity-encoded forms (already decoded by
// the XML parser) cannot hide the scheme. Case is ignored.
func checkRef(value string) error {
	v := strings.Map(func(r rune) rune {
		if r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, value)
	v = strings.Trim(v, " \x00\x01\x02\x03\x04\x05\x06\x07\x08\x0b\x0c\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f")
	lower := strings.ToLower(v)
	if v == "" || strings.HasPrefix(v, "#") || isAllowedDataImage(lower) {
		return nil
	}
	switch {
	case strings.HasPrefix(lower, "javascript:"),
		strings.HasPrefix(lower, "vbscript:"),
		strings.HasPrefix(lower, "data:text/html"),
		strings.HasPrefix(lower, "data:image/svg+xml"),
		strings.HasPrefix(lower, "data:application/xhtml"):
		return unsafeSVGError()
	}
	return externalSVGError()
}

// isAllowedDataImage reports whether lower (an already-lowercased URL
// value) is an embedded raster of an allowed type:
// data:image/png, data:image/jpeg or data:image/gif followed by a
// parameter (';') or the data itself (','). data:image/pngx and
// data:image/svg+xml do not pass.
func isAllowedDataImage(lower string) bool {
	for _, mime := range []string{"data:image/png", "data:image/jpeg", "data:image/gif"} {
		if strings.HasPrefix(lower, mime) && len(lower) > len(mime) &&
			(lower[len(mime)] == ';' || lower[len(mime)] == ',') {
			return true
		}
	}
	return false
}

// cssTrigger reports whether an attribute value carries a fetching
// CSS form — url(...), @import, image-set(...) or image(...) — and
// so must run through checkCSS even though the attribute is not a
// style attribute (fill="image-set('https://...')"). It mirrors
// checkCSS's normalisation, whitespace-free copy included, so an
// obfuscated spelling triggers the same check that rejects it.
func cssTrigger(value string) bool {
	normalized := normalizeCSS(value)
	if len(cssURLTargets(normalized)) > 0 {
		return true
	}
	compact := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n', '\f':
			return -1
		}
		return r
	}, normalized)
	return strings.Contains(compact, "@import") ||
		strings.Contains(compact, "image-set(") ||
		strings.Contains(compact, "image(")
}

// checkCSS applies the reference policy to a chunk of CSS (a <style>
// element's whole text, a style attribute, a SMIL animated value,
// or an attribute value carrying a fetching CSS form): @import is
// rejected outright (an embedded data:text/css import could itself
// import externally, and no die-cut file needs one), image-set(...)
// is rejected outright (its string form fetches without url(...)),
// every url(...) target and every image(...) source — the whole
// fallback list, not only the first — must pass checkRef (so
// image("#fragment",red) and image("data:image/png;...") stay
// allowed, image("#fragment","https://...") does not), and the
// script vectors
// javascript:/vbscript:/expression()/behavior: are rejected.
//
// This is normalisation-based checking, not a full CSS parser:
// comments are stripped, CSS escapes decoded and case folded first,
// and the keyword checks also run on a whitespace-free copy, so
// @\69mport, u\72l(...), url ( ... ) and url(/*x*/https://...) are
// all caught. The honest limit: a keyword spelled across a string
// boundary or split by a comment in a place CSS itself would not
// join (u/**/rl() is not a url function to a browser) is treated
// strictly — such a file is rejected rather than waved through —
// while a fetch spelled in a form CSS tokenisation would not
// recognise as @import/url()/image-set() in the first place does
// not fetch in a viewer either.
func checkCSS(css string) error {
	normalized := normalizeCSS(css)
	compact := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n', '\f':
			return -1
		}
		return r
	}, normalized)
	if strings.Contains(compact, "@import") ||
		strings.Contains(compact, "image-set(") {
		return externalSVGError()
	}
	if strings.Contains(compact, "javascript:") ||
		strings.Contains(compact, "vbscript:") ||
		strings.Contains(compact, "expression(") ||
		strings.Contains(compact, "behavior:") {
		return unsafeSVGError()
	}
	for _, target := range cssURLTargets(normalized) {
		if err := checkRef(target); err != nil {
			return err
		}
	}
	for _, target := range cssImageTargets(normalized) {
		if err := checkRef(target); err != nil {
			return err
		}
	}
	return nil
}

// normalizeCSS strips /*...*/ comments, decodes CSS escapes and
// folds case, so the checks in checkCSS see the tokens a CSS parser
// would. Comment stripping is string-aware, as a CSS parser's is:
// a /* or */ inside a quoted string is string content, not a
// comment delimiter, so content:"/*" ... url(https://...) ...
// content:"*/" cannot hide the fetch between the two strings from
// the checker while a viewer executes it. Inside a string a
// backslash escapes the next byte (content:"\"/*" is one string),
// and an unescaped newline ends the string (a CSS bad-string
// token), exposing what follows to the checks. Inside a comment,
// quotes are ignored and the first */ ends it, as in CSS. Comment
// removal joins the surrounding text (stricter than CSS, which
// would split an identifier there — see checkCSS). Byte scanning
// is safe: UTF-8 continuation bytes never equal the ASCII quote,
// backslash, slash or star bytes being matched.
func normalizeCSS(css string) string {
	var b strings.Builder
	b.Grow(len(css))
	for i := 0; i < len(css); {
		c := css[i]
		switch {
		case c == '"' || c == '\'':
			// Copy the string verbatim, quotes included; only a
			// comment outside a string is stripped.
			b.WriteByte(c)
			i++
			for i < len(css) {
				if css[i] == '\\' && i+1 < len(css) {
					b.WriteString(css[i : i+2])
					i += 2
					continue
				}
				if css[i] == '\n' || css[i] == '\r' {
					break // bad string: CSS ends it at the newline
				}
				b.WriteByte(css[i])
				i++
				if css[i-1] == c {
					break
				}
			}
		case c == '/' && i+1 < len(css) && css[i+1] == '*':
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				i = len(css) // unterminated comment: CSS closes it at EOF
			} else {
				i += 2 + end + 2
			}
		default:
			b.WriteByte(c)
			i++
		}
	}
	return strings.ToLower(decodeCSSEscapes(b.String()))
}

// decodeCSSEscapes resolves CSS escape sequences: \XX… (1–6 hex
// digits, one optional whitespace terminator) is a code point, \<c>
// is c itself, and a backslash-newline is a line continuation. This
// is what turns @\69mport and u\72l( into @import and url(.
func decodeCSSEscapes(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	for i := 0; i < len(runes); i++ {
		if runes[i] != '\\' {
			b.WriteRune(runes[i])
			continue
		}
		i++
		if i >= len(runes) {
			b.WriteRune('\uFFFD')
			break
		}
		c := runes[i]
		switch {
		case c == '\n' || c == '\f':
			// line continuation: both characters vanish
		case c == '\r':
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
		case isHexDigit(c):
			value := 0
			for n := 0; n < 6 && i < len(runes) && isHexDigit(runes[i]); n++ {
				value = value*16 + hexValue(runes[i])
				i++
			}
			i-- // step back onto the last hex digit; loop advances
			// One whitespace terminator is part of the escape.
			if i+1 < len(runes) {
				switch runes[i+1] {
				case ' ', '\t', '\n', '\f':
					i++
				case '\r':
					i++
					if i+1 < len(runes) && runes[i+1] == '\n' {
						i++
					}
				}
			}
			if value == 0 || value > 0x10FFFF || (value >= 0xD800 && value <= 0xDFFF) {
				b.WriteRune('\uFFFD')
			} else {
				b.WriteRune(rune(value))
			}
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

func isHexDigit(r rune) bool {
	return ('0' <= r && r <= '9') || ('a' <= r && r <= 'f') || ('A' <= r && r <= 'F')
}

func hexValue(r rune) int {
	switch {
	case '0' <= r && r <= '9':
		return int(r - '0')
	case 'a' <= r && r <= 'f':
		return int(r-'a') + 10
	default:
		return int(r-'A') + 10
	}
}

// cssURLTargets extracts the target of every url(...) in normalized
// CSS (see normalizeCSS), tolerating whitespace between url and (
// and quoted or unquoted targets. An unterminated url( yields its
// target up to the end of input, so it fails checkRef closed rather
// than being skipped.
func cssURLTargets(normalized string) []string {
	var targets []string
	rest := normalized
	for {
		i := strings.Index(rest, "url")
		if i < 0 {
			return targets
		}
		rest = rest[i+len("url"):]
		trimmed := strings.TrimLeft(rest, " \t\r\n\f")
		if !strings.HasPrefix(trimmed, "(") {
			continue
		}
		rest = strings.TrimLeft(trimmed[1:], " \t\r\n\f")
		if rest == "" {
			targets = append(targets, "")
			return targets
		}
		if q := rest[0]; q == '"' || q == '\'' {
			rest = rest[1:]
			end := strings.IndexByte(rest, q)
			if end < 0 {
				targets = append(targets, rest)
				return targets
			}
			targets = append(targets, rest[:end])
			rest = rest[end+1:]
			continue
		}
		end := strings.IndexAny(rest, ") \t\r\n\f")
		if end < 0 {
			targets = append(targets, rest)
			return targets
		}
		targets = append(targets, rest[:end])
		rest = rest[end:]
	}
}

// cssImageTargets extracts every source of every CSS image(...)
// function in normalized CSS (see normalizeCSS) — the CSS Images 4
// string form background:image("https://..."), including nested in
// cross-fade(image('...'),red), and the whole fallback list
// image("#a","https://..."): the argument list is scanned entire,
// so a fragment or embedded-raster first source cannot wave an
// external fallback through. Every quoted string anywhere in the
// list is returned for checkRef, so image("#fragment","#b") and an
// embedded data:image/png|jpeg|gif stay allowed. Every
// comma-separated unquoted token at the top level of the list is
// returned too, except a final colour / ltr / rtl keyword
// (image("#a",red)) and a leading ltr/rtl direction tag
// (image(ltr "#a",red)); a lone image(red) is still returned and
// held to checkRef (stricter than CSS — no die-cut file uses it,
// and strictness here cannot wave a fetch through). A url(...)
// source is not returned: cssURLTargets already governs that
// target; a nested image(...) source is governed by its own
// argument list. Any other function at the top level of the list
// is returned by name and so rejected, except a final colour
// function (image("#a",rgb(255,0,0))). The name must stand alone:
// myimage(...) is a different function that fetches nothing, and
// image-set(...) is rejected outright in checkCSS, not parsed
// here. An unterminated image("... or image(#a,https://... yields
// its sources up to the end of input, failing checkRef closed.
//
// The scan is a single pass with a parenthesis stack: each frame
// records the top-level items of one image(...) list, evaluated
// when its closing paren (or end of input) is reached, so nested
// image(...) lists are checked without rescanning.
func cssImageTargets(normalized string) []string {
	type item struct {
		value    string
		quoted   bool
		function bool
		segment  int
	}
	type frame struct {
		image   bool
		items   []item
		segment int
	}
	var targets []string
	var stack []frame
	imageDepth := 0
	// evaluate appends the unquoted top-level targets of a closed
	// image frame; quoted items were appended as they were scanned.
	evaluate := func(f frame) {
		if len(f.items) == 0 {
			targets = append(targets, "")
			return
		}
		for idx, it := range f.items {
			if it.quoted {
				continue
			}
			last := idx == len(f.items)-1
			if it.function {
				if it.value == "url" || it.value == "image" {
					continue
				}
				if last && idx > 0 && isCSSColorFunction(it.value) {
					continue
				}
				targets = append(targets, it.value)
				continue
			}
			if last && idx > 0 &&
				(it.value == "ltr" || it.value == "rtl" || isCSSColorKeyword(it.value)) {
				continue
			}
			if (it.value == "ltr" || it.value == "rtl") &&
				idx+1 < len(f.items) && f.items[idx+1].segment == it.segment {
				continue
			}
			targets = append(targets, it.value)
		}
	}
	record := func(it item) {
		if len(stack) > 0 && stack[len(stack)-1].image {
			top := &stack[len(stack)-1]
			it.segment = top.segment
			top.items = append(top.items, it)
		}
	}
	push := func(image bool) {
		stack = append(stack, frame{image: image})
		if image {
			imageDepth++
		}
	}
	pop := func() {
		if len(stack) == 0 {
			return
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if top.image {
			imageDepth--
			evaluate(top)
		}
	}
	isSpace := func(c byte) bool {
		return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f'
	}
	for i := 0; i < len(normalized); {
		c := normalized[i]
		switch {
		case isSpace(c):
			i++
		case c == ',':
			if len(stack) > 0 && stack[len(stack)-1].image {
				stack[len(stack)-1].segment++
			}
			i++
		case c == ')':
			pop()
			i++
		case c == '(':
			// A parenthesised group with no function name inside
			// an image list is no source grammar; record it so it
			// fails checkRef rather than hiding its contents.
			record(item{value: "("})
			push(false)
			i++
		case c == '"' || c == '\'':
			rest := normalized[i+1:]
			end := strings.IndexByte(rest, c)
			var value string
			if end < 0 {
				value = rest
				i = len(normalized)
			} else {
				value = rest[:end]
				i += 1 + end + 1
			}
			if imageDepth > 0 {
				targets = append(targets, value)
			}
			record(item{value: value, quoted: true})
		default:
			start := i
			for i < len(normalized) {
				c = normalized[i]
				if isSpace(c) || c == ',' || c == '(' || c == ')' || c == '"' || c == '\'' {
					break
				}
				i++
			}
			token := normalized[start:i]
			// A function name is the trailing identifier run of
			// the token, so .image( and foo:image( still count
			// as image( while myimage( and -webkit-image( do not.
			name := token
			for j := len(token) - 1; j >= 0; j-- {
				b := token[j]
				if b == '-' || b == '_' || b >= 0x80 ||
					('a' <= b && b <= 'z') || ('0' <= b && b <= '9') {
					continue
				}
				name = token[j+1:]
				break
			}
			// Function form: '(' next, whitespace tolerated.
			j := i
			for j < len(normalized) && isSpace(normalized[j]) {
				j++
			}
			if j < len(normalized) && normalized[j] == '(' {
				if name == "" {
					name = token
				}
				record(item{value: name, function: true})
				push(name == "image")
				i = j + 1
				continue
			}
			record(item{value: token})
		}
	}
	for len(stack) > 0 {
		pop()
	}
	return targets
}

// isCSSColorFunction reports whether name is a CSS colour function,
// allowed as the final image(...) fallback: image("#a",rgb(0,0,0)).
func isCSSColorFunction(name string) bool {
	switch name {
	case "rgb", "rgba", "hsl", "hsla", "hwb",
		"lab", "lch", "oklab", "oklch", "color", "color-mix":
		return true
	}
	return false
}

// isCSSColorKeyword reports whether token is a CSS named colour
// (plus transparent/currentcolor), allowed as the final image(...)
// fallback: image("#a",red). Normalized CSS is already lowercased.
func isCSSColorKeyword(token string) bool {
	switch token {
	case "aliceblue", "antiquewhite", "aqua", "aquamarine", "azure",
		"beige", "bisque", "black", "blanchedalmond", "blue",
		"blueviolet", "brown", "burlywood", "cadetblue", "chartreuse",
		"chocolate", "coral", "cornflowerblue", "cornsilk", "crimson",
		"currentcolor", "cyan", "darkblue", "darkcyan", "darkgoldenrod",
		"darkgray", "darkgreen", "darkgrey", "darkkhaki", "darkmagenta",
		"darkolivegreen", "darkorange", "darkorchid", "darkred",
		"darksalmon", "darkseagreen", "darkslateblue", "darkslategray",
		"darkslategrey", "darkturquoise", "darkviolet", "deeppink",
		"deepskyblue", "dimgray", "dimgrey", "dodgerblue", "firebrick",
		"floralwhite", "forestgreen", "fuchsia", "gainsboro",
		"ghostwhite", "gold", "goldenrod", "gray", "green",
		"greenyellow", "grey", "honeydew", "hotpink", "indianred",
		"indigo", "ivory", "khaki", "lavender", "lavenderblush",
		"lawngreen", "lemonchiffon", "lightblue", "lightcoral",
		"lightcyan", "lightgoldenrodyellow", "lightgray", "lightgreen",
		"lightgrey", "lightpink", "lightsalmon", "lightseagreen",
		"lightskyblue", "lightslategray", "lightslategrey",
		"lightsteelblue", "lightyellow", "lime", "limegreen", "linen",
		"magenta", "maroon", "mediumaquamarine", "mediumblue",
		"mediumorchid", "mediumpurple", "mediumseagreen",
		"mediumslateblue", "mediumspringgreen", "mediumturquoise",
		"mediumvioletred", "midnightblue", "mintcream", "mistyrose",
		"moccasin", "navajowhite", "navy", "oldlace", "olive",
		"olivedrab", "orange", "orangered", "orchid", "palegoldenrod",
		"palegreen", "paleturquoise", "palevioletred", "papayawhip",
		"peachpuff", "peru", "pink", "plum", "powderblue", "purple",
		"rebeccapurple", "red", "rosybrown", "royalblue", "saddlebrown",
		"salmon", "sandybrown", "seagreen", "seashell", "sienna",
		"silver", "skyblue", "slateblue", "slategray", "slategrey",
		"snow", "springgreen", "steelblue", "tan", "teal", "thistle",
		"tomato", "transparent", "turquoise", "violet", "wheat",
		"white", "whitesmoke", "yellow", "yellowgreen":
		return true
	}
	return false
}

func isAllLetters(s string) bool {
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return len(s) > 0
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
