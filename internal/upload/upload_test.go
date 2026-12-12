package upload_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"printflow-go/internal/upload"
)

const maxTest = 10 << 20

var (
	pdfBytes  = []byte("%PDF-1.7\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	jpegBytes = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	pngBytes  = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00}
	svgClean  = []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><rect x="1" y="1" width="8" height="8"/></svg>`)
)

// --- Validate: allowlist + magic bytes ---

func TestValidateAcceptsAllowlistedTypes(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		file string
		ext  string
	}{
		{"svg bare", svgClean, "die-cut.svg", ".svg"},
		{"svg xml declaration", []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" + string(svgClean)), "die-cut.svg", ".svg"},
		{"svg BOM and whitespace", append([]byte("\xef\xbb\xbf \n\t"), svgClean...), "die-cut.svg", ".svg"},
		{"svg comment before root", []byte("<?xml version=\"1.0\"?><!-- Created with Inkscape -->" + string(svgClean)), "die-cut.svg", ".svg"},
		{"svg bare doctype (Illustrator/Corel)", []byte("<?xml version=\"1.0\"?><!DOCTYPE svg PUBLIC \"-//W3C//DTD SVG 1.1//EN\" \"http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd\">" + string(svgClean)), "die-cut.svg", ".svg"},
		{"pdf", pdfBytes, "artwork.pdf", ".pdf"},
		{"ai is pdf-based", pdfBytes, "artwork.ai", ".ai"},
		{"jpg", jpegBytes, "photo.jpg", ".jpg"},
		{"jpeg", jpegBytes, "photo.jpeg", ".jpeg"},
		{"png", pngBytes, "photo.png", ".png"},
		{"uppercase ext", pdfBytes, "ARTWORK.PDF", ".pdf"},
		{"mixed case ext", svgClean, "Die-Cut.SvG", ".svg"},
		{"double ext, real one last", svgClean, "evil.php.svg", ".svg"},
		{"path in filename ignored", pdfBytes, "../../etc/artwork.pdf", ".pdf"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext, err := upload.Validate(bytes.NewReader(tc.data), tc.file, maxTest)
			if err != nil {
				t.Fatalf("Validate(%q) error = %v, want nil", tc.file, err)
			}
			if ext != tc.ext {
				t.Fatalf("Validate(%q) ext = %q, want %q", tc.file, ext, tc.ext)
			}
		})
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		file string
		max  int64
		kind error
	}{
		{"php even with pdf magic", pdfBytes, "evil.php", maxTest, upload.ErrUnsupportedType},
		{"php with php content", []byte("<?php system($_GET['c']); ?>"), "evil.php", maxTest, upload.ErrUnsupportedType},
		{"exe", []byte("MZ\x90\x00"), "evil.exe", maxTest, upload.ErrUnsupportedType},
		{"html", []byte("<html></html>"), "page.html", maxTest, upload.ErrUnsupportedType},
		{"no extension", pdfBytes, "artwork", maxTest, upload.ErrUnsupportedType},
		{"trailing dot", pdfBytes, "artwork.", maxTest, upload.ErrUnsupportedType},
		{"trailing space in ext", pdfBytes, "artwork.pdf ", maxTest, upload.ErrUnsupportedType},
		{"double ext php last", pdfBytes, "artwork.pdf.php", maxTest, upload.ErrUnsupportedType},
		{"pdf magic with svg ext", pdfBytes, "artwork.svg", maxTest, upload.ErrTypeMismatch},
		{"svg content with pdf ext", svgClean, "artwork.pdf", maxTest, upload.ErrTypeMismatch},
		{"jpeg magic with png ext", jpegBytes, "photo.png", maxTest, upload.ErrTypeMismatch},
		{"png magic with jpg ext", pngBytes, "photo.jpg", maxTest, upload.ErrTypeMismatch},
		{"ai without pdf magic", []byte("not a pdf at all"), "artwork.ai", maxTest, upload.ErrTypeMismatch},
		{"html renamed svg", []byte("<html><body>hi</body></html>"), "artwork.svg", maxTest, upload.ErrTypeMismatch},
		{"svgfoo is not svg", []byte("<svgfoo></svgfoo>"), "artwork.svg", maxTest, upload.ErrTypeMismatch},
		{"doctype with entity subset", []byte("<!DOCTYPE svg [<!ENTITY x \"y\">]><svg></svg>"), "artwork.svg", maxTest, upload.ErrTypeMismatch},
		{"truncated png magic", []byte{0x89, 0x50}, "photo.png", maxTest, upload.ErrTypeMismatch},
		{"empty pdf", nil, "artwork.pdf", maxTest, upload.ErrEmptyFile},
		{"empty svg", []byte{}, "artwork.svg", maxTest, upload.ErrEmptyFile},
		{"oversize", pdfBytes, "artwork.pdf", int64(len(pdfBytes) - 1), upload.ErrTooLarge},
		{"oversize svg", svgClean, "artwork.svg", 10, upload.ErrTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext, err := upload.Validate(bytes.NewReader(tc.data), tc.file, tc.max)
			if err == nil {
				t.Fatalf("Validate(%q) = %q, nil; want error", tc.file, ext)
			}
			if !errors.Is(err, tc.kind) {
				t.Fatalf("Validate(%q) error = %v, want kind %v", tc.file, err, tc.kind)
			}
			if !upload.IsUploadError(err) {
				t.Fatalf("Validate(%q) error = %v, want IsUploadError true (422 Arabic)", tc.file, err)
			}
			if !strings.ContainsAny(err.Error(), "ابتثجحخدذرزسشصضطظعغفقكلمنهوي") {
				t.Fatalf("Validate(%q) error %q has no Arabic user message", tc.file, err)
			}
		})
	}
}

func TestValidateExactlyMaxBytesAccepted(t *testing.T) {
	ext, err := upload.Validate(bytes.NewReader(pdfBytes), "a.pdf", int64(len(pdfBytes)))
	if err != nil || ext != ".pdf" {
		t.Fatalf("Validate at exactly maxBytes = %q, %v; want .pdf, nil", ext, err)
	}
}

// Validate must not read unboundedly: a reader that would produce far
// more than maxBytes is cut off and rejected as oversize.
func TestValidateDoesNotReadUnbounded(t *testing.T) {
	r := &countingReader{data: bytes.Repeat([]byte("A"), 1<<20)}
	_, err := upload.Validate(r, "a.pdf", 1024)
	if !errors.Is(err, upload.ErrTooLarge) {
		t.Fatalf("error = %v, want ErrTooLarge", err)
	}
	if r.read > 1025 {
		t.Fatalf("Validate read %d bytes with maxBytes=1024, want at most 1025", r.read)
	}
}

type countingReader struct {
	data []byte
	pos  int
	read int
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.pos >= len(c.data) {
		return 0, errors.New("eof sentinel") // never reached in this test
	}
	n := copy(p, c.data[c.pos:])
	c.pos += n
	c.read += n
	return n, nil
}

func TestValidateBytesMatchesValidate(t *testing.T) {
	ext, err := upload.ValidateBytes(svgClean, "a.svg", maxTest)
	if err != nil || ext != ".svg" {
		t.Fatalf("ValidateBytes = %q, %v; want .svg, nil", ext, err)
	}
	if _, err := upload.ValidateBytes(pdfBytes, "a.svg", maxTest); !errors.Is(err, upload.ErrTypeMismatch) {
		t.Fatalf("ValidateBytes mismatch error = %v, want ErrTypeMismatch", err)
	}
}

// --- SanitizeSVG: reject, never strip ---

func TestSanitizeSVGAcceptsClean(t *testing.T) {
	cases := []struct {
		name string
		data string
	}{
		{"bare", string(svgClean)},
		{"xml declaration", `<?xml version="1.0" encoding="UTF-8"?>` + string(svgClean)},
		{"internal use href", `<svg xmlns="http://www.w3.org/2000/svg"><defs><path id="p" d="M0 0h10"/></defs><use href="#p"/></svg>`},
		{"xlink internal href", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="#p"/></svg>`},
		{"embedded raster image", `<svg xmlns="http://www.w3.org/2000/svg"><image href="data:image/png;base64,iVBORw0KGgo="/></svg>`},
		{"text mentioning onload word", `<svg xmlns="http://www.w3.org/2000/svg"><text>online orders</text></svg>`},
		{"style element plain", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{fill:#000}</style><rect class="a"/></svg>`},
		{"animate motion", `<svg xmlns="http://www.w3.org/2000/svg"><rect><animate attributeName="x" values="0;10" dur="1s"/></rect></svg>`},
		{"bare doctype", `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`},
		{"common entity in text", `<svg xmlns="http://www.w3.org/2000/svg"><text>50&nbsp;cm &copy; shop</text></svg>`},
		// External-reference policy: only #fragment refs and embedded
		// data:image/png|jpeg|gif survive; everything below is one of
		// those (or plain text that fetches nothing).
		{"embedded jpeg image", `<svg xmlns="http://www.w3.org/2000/svg"><image href="data:image/jpeg;base64,/9j/4AAQ"/></svg>`},
		{"embedded gif image", `<svg xmlns="http://www.w3.org/2000/svg"><image href="data:image/gif;base64,R0lGODlh"/></svg>`},
		{"anchor fragment href", `<svg xmlns="http://www.w3.org/2000/svg"><a href="#section"><text>x</text></a></svg>`},
		{"empty href", `<svg xmlns="http://www.w3.org/2000/svg"><a href=""><text>x</text></a></svg>`},
		{"gradient xlink fragment", `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><linearGradient id="g"/><linearGradient xlink:href="#g"/></svg>`},
		{"fill paint server fragment", `<svg xmlns="http://www.w3.org/2000/svg"><rect fill="url(#grad)"/></svg>`},
		{"style element fragment url", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{fill:url(#grad)}</style><rect class="a"/></svg>`},
		{"style attribute fragment url", `<svg xmlns="http://www.w3.org/2000/svg"><rect style="fill:url( #grad )"/></svg>`},
		{"style embedded raster url", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:url(data:image/png;base64,iVBORw0KGgo=)}</style><rect class="a"/></svg>`},
		{"url mentioned in text fetches nothing", `<svg xmlns="http://www.w3.org/2000/svg"><text>see https://example.com/shop</text></svg>`},
		{"animate href between fragments", `<svg xmlns="http://www.w3.org/2000/svg"><a href="#a"><animate attributeName="href" values="#a;#b"/></a></svg>`},
		{"set href to fragment", `<svg xmlns="http://www.w3.org/2000/svg"><a href="#a"><set attributeName="href" to="#b"/></a></svg>`},
		// Fix round (review of 830e4e0): comment markers inside CSS
		// strings are string content, not comments — with nothing
		// fetching between them the file is clean.
		{"comment markers inside css strings fetch nothing", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{content:"/*"}.b{fill:red}.c{content:"*/"}</style></svg>`},
		{"real css comment mentioning import fetches nothing", `<svg xmlns="http://www.w3.org/2000/svg"><style>/* @import "https://evil.example/x.css"; */.a{fill:red}</style></svg>`},
		{"css image fragment string", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image("#grad")}</style></svg>`},
		{"css image embedded raster string", `<svg xmlns="http://www.w3.org/2000/svg"><rect style="background:image('data:image/png;base64,iVBORw0KGgo=')"/></svg>`},
		{"css cross-fade embedded raster", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:cross-fade(image('data:image/gif;base64,R0lGODlh'),red)}</style></svg>`},
		{"css image url fragment", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image(url(#grad))}</style></svg>`},
		// Fix round 2: image() fallback list — a fragment/embedded
		// first source with a colour or fragment fallback is clean.
		{"css image fragment with colour fallback", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image("#a",red)}</style></svg>`},
		{"css image fragment with fragment fallback", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image("#a","#b")}</style></svg>`},
		{"css image embedded raster with colour fallback", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image("data:image/png;base64,iVBORw0=",red)}</style></svg>`},
		{"css image url fragment with colour fallback", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image(url(#a),red)}</style></svg>`},
		{"css image direction tag fragment colour", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image(ltr "#a",red)}</style></svg>`},
		{"css image fragment with rtl fallback", `<svg xmlns="http://www.w3.org/2000/svg"><style>.a{background:image("#a",rtl)}</style></svg>`},
		{"animate style to plain css", `<svg xmlns="http://www.w3.org/2000/svg"><rect><animate attributeName="style" values="fill:red;fill:blue"/></rect></svg>`},
		{"animate background-image to fragment url", `<svg xmlns="http://www.w3.org/2000/svg"><rect><animate attributeName="background-image" values="url(#grad)"/></rect></svg>`},
		{"doctype system w3c dtd", `<!DOCTYPE svg SYSTEM "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd"><svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`},
		{"doctype public w3c https dtd single quotes", `<!DOCTYPE svg PUBLIC '-//W3C//DTD SVG 1.1//EN' 'https://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd'><svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`},
		{"bare doctype no external id", `<!DOCTYPE svg><svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`},
		// Accepted residual, documented in the package doc: a
		// standalone <param> fetches nothing (its only parents,
		// <object>/<applet>, are banned elements).
		{"standalone param is inert", `<svg xmlns="http://www.w3.org/2000/svg"><param name="movie" value="https://evil.example/x.swf"/></svg>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := upload.SanitizeSVG([]byte(tc.data))
			if err != nil {
				t.Fatalf("SanitizeSVG error = %v, want nil", err)
			}
			if string(out) != tc.data {
				t.Fatalf("SanitizeSVG modified clean SVG:\n got %q\nwant %q", out, tc.data)
			}
		})
	}
}

func TestSanitizeSVGRejects(t *testing.T) {
	cases := []struct{ name, data string }{
		{"script element", `<svg onload="alert(1)"><script>alert(2)</script></svg>`},
		{"script uppercase", `<svg><SCRIPT>alert(1)</SCRIPT></svg>`},
		{"script with attrs", `<svg><script type="text/javascript">alert(1)</script></svg>`},
		{"onload handler", `<svg onload="alert(1)"><rect/></svg>`},
		{"onclick handler spaced", `<svg><rect onclick = "alert(1)"/></svg>`},
		{"onerror uppercase", `<svg><image ONERROR="alert(1)"/></svg>`},
		{"href javascript", `<svg><a href="javascript:alert(1)"><text>x</text></a></svg>`},
		{"href javascript spaced and cased", `<svg><a href="  JaVaScRiPt:alert(1)"><text>x</text></a></svg>`},
		{"href javascript entity encoded", `<svg><a href="&#106;avascript:alert(1)"><text>x</text></a></svg>`},
		{"xlink href javascript", `<svg xmlns:xlink="http://www.w3.org/1999/xlink"><a xlink:href="javascript:alert(1)"><text>x</text></a></svg>`},
		{"foreignObject", `<svg><foreignObject><body xmlns="http://www.w3.org/1999/xhtml">x</body></foreignObject></svg>`},
		{"iframe", `<svg><iframe src="https://evil.example"></iframe></svg>`},
		{"object embed", `<svg><object data="evil.swf"></object></svg>`},
		{"doctype entity", `<!DOCTYPE svg [<!ENTITY x "y">]><svg><text>&x;</text></svg>`},
		{"xml-stylesheet pi", `<?xml-stylesheet type="text/xsl" href="evil.xsl"?><svg></svg>`},
		{"animate href to javascript", `<svg><a><animate attributeName="href" values="javascript:alert(1)"/></a></svg>`},
		{"data html href", `<svg><a href="data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg=="><text>x</text></a></svg>`},
		{"nested svg script", `<svg><svg><script>alert(1)</script></svg></svg>`},
		{"script after root closes", `<svg><rect/></svg><script>alert(1)</script>`},
		{"href javascript tab entity", "<svg><a href=\"java&#9;script:alert(1)\"><text>x</text></a></svg>"},
		{"not svg root", `<html><body>hi</body></html>`},
		{"malformed xml", `<svg><rect></svg>`},
		{"empty", ``},
		// External references: a downloaded SVG opened in a viewer or
		// editor fetches these (tracking, mutable content), so every
		// non-#fragment, non-embedded-raster reference is rejected,
		// however it is obfuscated.
		{"image href http", `<svg><image href="http://evil.example/track.png"/></svg>`},
		{"image href https", `<svg><image href="https://evil.example/track.png"/></svg>`},
		{"image href protocol-relative", `<svg><image href="//evil.example/track.png"/></svg>`},
		{"image href file", `<svg><image href="file:///etc/passwd"/></svg>`},
		{"image href ftp", `<svg><image href="ftp://evil.example/x.png"/></svg>`},
		{"image href blob", `<svg><image href="blob:https://evil.example/1234"/></svg>`},
		{"image href relative file (linked raster)", `<svg><image href="photo.jpg"/></svg>`},
		{"image href parent relative", `<svg><image href="../photo.jpg"/></svg>`},
		{"image href absolute path", `<svg><image href="/images/photo.jpg"/></svg>`},
		{"image href backslash protocol-relative", `<svg><image href="\\evil.example\track.png"/></svg>`},
		{"image xlink href https", `<svg xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="https://evil.example/x.png"/></svg>`},
		{"use href external file fragment", `<svg><use href="other.svg#p"/></svg>`},
		{"feImage href https", `<svg><filter><feImage href="https://evil.example/x.png"/></filter></svg>`},
		{"mpath href https", `<svg><animateMotion><mpath href="https://evil.example/x.svg#p"/></animateMotion></svg>`},
		{"cursor href https", `<svg><cursor href="https://evil.example/c.cur"/></svg>`},
		{"anchor href https", `<svg><a href="https://evil.example/"><text>x</text></a></svg>`},
		{"anchor href mailto", `<svg><a href="mailto:someone@example.com"><text>x</text></a></svg>`},
		{"src https", `<svg><image src="https://evil.example/x.png"/></svg>`},
		{"poster https", `<svg><video poster="https://evil.example/x.png"/></svg>`},
		{"srcset https", `<svg><image srcset="https://evil.example/x.png 1x"/></svg>`},
		{"href https entity encoded", `<svg><image href="&#104;ttps://evil.example/x.png"/></svg>`},
		{"href https tab in scheme", "<svg><image href=\"ht&#9;tps://evil.example/x.png\"/></svg>"},
		{"href https spaced and cased", `<svg><image href="  HTTPS://evil.example/x.png"/></svg>`},
		{"data svg+xml image", `<svg><image href="data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="/></svg>`},
		{"data webp image not in allowance", `<svg><image href="data:image/webp;base64,UklGRg=="/></svg>`},
		{"data font not in allowance", `<svg><style>@font-face{src:url(data:font/woff2;base64,d09GMg==)}</style></svg>`},
		{"style import url https", `<svg><style>@import url(https://evil.example/x.css);</style></svg>`},
		{"style import string https", `<svg><style>@import "https://evil.example/x.css";</style></svg>`},
		{"style import data css", `<svg><style>@import "data:text/css,.a{color:red}";</style></svg>`},
		{"style import css-escaped", `<svg><style>@\69mport "https://evil.example/x.css";</style></svg>`},
		{"style import split by xml comment", `<svg><style>@imp<!--x-->ort "https://evil.example/x.css";</style></svg>`},
		{"style element url https", `<svg><style>.a{fill:url(https://evil.example/x.png)}</style><rect class="a"/></svg>`},
		{"style element url relative", `<svg><style>.a{background:url(photo.jpg)}</style></svg>`},
		{"style element url quoted protocol-relative", `<svg><style>.a{background:url('//evil.example/x.png')}</style></svg>`},
		{"style element url entity encoded", `<svg><style>.a{fill:url(&#104;ttps://evil.example/x.png)}</style></svg>`},
		{"style element url comment padded", `<svg><style>.a{fill:url(/*x*/https://evil.example/x.png)}</style></svg>`},
		{"style element url css-escaped name", `<svg><style>.a{fill:u\72l(https://evil.example/x.png)}</style></svg>`},
		{"style element url whitespace split", `<svg><style>.a{fill:url (https://evil.example/x.png)}</style></svg>`},
		{"style element image-set https", `<svg><style>.a{background:image-set("https://evil.example/x.png" 1x)}</style></svg>`},
		{"style attribute url https", `<svg><rect style="fill:url(https://evil.example/x.png)"/></svg>`},
		{"fill attribute url https", `<svg><rect fill="url(https://evil.example/x.png)"/></svg>`},
		{"clip-path attribute url relative", `<svg><rect clip-path="url(clip.svg#c)"/></svg>`},
		{"animate href values https", `<svg><a><animate attributeName="href" values="https://evil.example/"/></a></svg>`},
		{"animate href values fragment then https", `<svg><a><animate attributeName="href" values="#a;https://evil.example/"/></a></svg>`},
		{"set href to https", `<svg><a><set attributeName="href" to="https://evil.example/"/></a></svg>`},
		{"animateTransform href to https", `<svg><a><animateTransform attributeName="href" to="https://evil.example/"/></a></svg>`},
		{"animate xlink href from relative", `<svg><a><animate attributeName="xlink:href" from="photo.jpg"/></a></svg>`},
		{"animate href attributeName cased and spaced", `<svg><a><animate attributeName=" HREF " values="https://evil.example/"/></a></svg>`},
		{"animate fill values url https", `<svg><rect><animate attributeName="fill" values="url(https://evil.example/x.png)"/></rect></svg>`},
		{"xml base makes fragment external", `<svg xml:base="https://evil.example/"><use href="#p"/></svg>`},
		{"style cdata import", `<svg><style><![CDATA[@import "https://evil.example/x.css";]]></style></svg>`},
		{"style url name entity split", `<svg><style>.a{fill:u&#114;l(https://evil.example/x.png)}</style></svg>`},
		{"fill url css-escaped name", `<svg><rect fill="u\72l(https://evil.example/x.png)"/></svg>`},
		{"set src to https", `<svg><image><set attributeName="src" to="https://evil.example/x.png"/></image></svg>`},
		// Fix round finding 1: comment delimiters inside CSS strings
		// must not hide the fetch between them from the checker —
		// a CSS parser does not treat them as comments there.
		{"style url hidden between comment-marker strings", `<svg><style>.a{content:"/*"}.b{background:url(https://evil.example/x.png)}.c{content:"*/"}</style></svg>`},
		{"style import hidden between comment-marker strings", `<svg><style>.a{content:"/*"}@import "https://evil.example/x.css";.c{content:"*/"}</style></svg>`},
		{"style image-set hidden between comment-marker strings", `<svg><style>.a{content:"/*"}.b{background:image-set('https://evil.example/x.png' 1x)}.c{content:"*/"}</style></svg>`},
		{"style attribute url hidden between comment-marker strings", `<svg><rect style="--x:'/*';background:url(https://evil.example/x.png);--y:'*/'"/></svg>`},
		{"style url hidden after escaped quote string", `<svg><style>.a{content:"\"/*"}.b{background:url(https://evil.example/x.png)}.c{content:"*/"}</style></svg>`},
		// Fix round finding 2: SMIL animating list-URL attributes
		// (srcset/imagesrcset/ping) or CSS-bearing attributes
		// (style/background-image/cursor/list-style-image) to an
		// external value — the same values are rejected written
		// directly, so animating to them is rejected too.
		{"animate srcset values https", `<svg><image><animate attributeName="srcset" values="https://evil.example/x.png 1x"/></image></svg>`},
		{"animate ping to https", `<svg><a><animate attributeName="ping" to="https://evil.example/"/></a></svg>`},
		{"set imagesrcset to https", `<svg><image><set attributeName="imagesrcset" to="https://evil.example/x.png"/></image></svg>`},
		{"animate srcset from relative", `<svg><image><animate attributeName="srcset" from="photo.jpg 1x"/></image></svg>`},
		{"animate ping by https", `<svg><a><animate attributeName="ping" by="https://evil.example/"/></a></svg>`},
		{"animate style values image-set https", `<svg><rect><animate attributeName="style" values="background-image:image-set('https://evil.example/x.png' 1x)"/></rect></svg>`},
		{"animate background-image values image-set https", `<svg><rect><animate attributeName="background-image" values="image-set('https://evil.example/x.png' 1x)"/></rect></svg>`},
		{"animate cursor values image-set https", `<svg><rect><animate attributeName="cursor" values="image-set('https://evil.example/x.cur' 1x),auto"/></rect></svg>`},
		{"animate list-style-image values image-set https", `<svg><rect><animate attributeName="list-style-image" values="image-set('https://evil.example/x.png' 1x)"/></rect></svg>`},
		{"animate style to import https", `<svg><rect><animate attributeName="style" to="@import 'https://evil.example/x.css'"/></rect></svg>`},
		{"fill attribute image-set https", `<svg><rect fill="image-set('https://evil.example/x.png' 1x)"/></svg>`},
		// Fix round finding 3: CSS image("...") string form, the
		// same fetch class as image-set(...).
		{"style element image string https", `<svg><style>.a{background:image("https://evil.example/x.png")}</style></svg>`},
		{"style attribute image string https", `<svg><rect style="background:image('https://evil.example/x.png')"/></svg>`},
		{"style cross-fade image string https", `<svg><style>.a{background:cross-fade(image('https://evil.example/x.png'),red)}</style></svg>`},
		{"style image string relative", `<svg><style>.a{background:image('photo.jpg')}</style></svg>`},
		{"fill attribute image string https", `<svg><rect fill="image('https://evil.example/x.png')"/></svg>`},
		{"animate background-image values image string https", `<svg><rect><animate attributeName="background-image" values="image('https://evil.example/x.png')"/></rect></svg>`},
		// Fix round 2 (re-review residual): image() fallback
		// arguments after the first source are loadable images too —
		// a fragment/embedded first argument must not wave an
		// external fallback through.
		{"style image fragment then https fallback", `<svg><style>.a{background:image("#a","https://evil.example/x.png")}</style></svg>`},
		{"style image embedded raster then https fallback", `<svg><style>.a{background:image("data:image/png;base64,iVBORw0=","https://evil.example/x.png")}</style></svg>`},
		{"style image url fragment then https fallback", `<svg><style>.a{background:image(url(#a),"https://evil.example/x.png")}</style></svg>`},
		{"style image unquoted fragment then https fallback", `<svg><style>.a{background:image(#a,https://evil.example/x.png)}</style></svg>`},
		{"style image fragment then relative fallback", `<svg><style>.a{background:image("#a",photo.jpg)}</style></svg>`},
		{"style cross-fade image fragment then https fallback", `<svg><style>.a{background:cross-fade(image("#a","https://evil.example/x.png"),red)}</style></svg>`},
		{"fill attribute image fragment then https fallback", `<svg><rect fill="image('#a','https://evil.example/x.png')"/></svg>`},
		{"animate background-image values image fragment then https fallback", `<svg><rect><animate attributeName="background-image" values="image('#a','https://evil.example/x.png')"/></rect></svg>`},
		{"style image fragment colour then https fallback", `<svg><style>.a{background:image("#a",red,"https://evil.example/x.png")}</style></svg>`},
		{"style nested image fragment then https fallback", `<svg><style>.a{background:image(image(#a,https://evil.example/x.png))}</style></svg>`},
		// Fix round finding 4: DOCTYPE external DTD identifiers are
		// allowlisted to W3C SVG DTDs; anything else (and the
		// xml-model PI / applet element) is rejected.
		{"doctype system evil dtd", `<!DOCTYPE svg SYSTEM "https://evil.example/x.dtd"><svg><rect/></svg>`},
		{"doctype public evil system dtd", `<!DOCTYPE svg PUBLIC "-//EVIL//DTD X//EN" "https://evil.example/x.dtd"><svg><rect/></svg>`},
		{"doctype w3c public id but evil system dtd", `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "https://evil.example/svg11.dtd"><svg><rect/></svg>`},
		{"doctype system relative dtd", `<!DOCTYPE svg SYSTEM "svg11.dtd"><svg><rect/></svg>`},
		{"xml-model pi", `<?xml-model href="https://evil.example/schema.rng"?><svg><rect/></svg>`},
		{"applet element", `<svg><applet code="Evil.class" codebase="https://evil.example/"/></svg>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := upload.SanitizeSVG([]byte(tc.data))
			if err == nil {
				t.Fatalf("SanitizeSVG accepted %s: %q", tc.name, out)
			}
			if !upload.IsUploadError(err) {
				t.Fatalf("SanitizeSVG(%s) error = %v, want IsUploadError true", tc.name, err)
			}
		})
	}
}

// A linked-raster SVG (the Illustrator default when images are not
// embedded) is rejected with an Arabic message that tells the user
// to embed the images in the file — not a generic "unsafe" refusal
// they cannot act on.
func TestSanitizeSVGExternalRefMessageSaysEmbed(t *testing.T) {
	_, err := upload.SanitizeSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="photo.jpg"/></svg>`))
	if err == nil {
		t.Fatal("SanitizeSVG accepted a linked raster image")
	}
	if !errors.Is(err, upload.ErrUnsafeSVG) {
		t.Fatalf("error = %v, want ErrUnsafeSVG kind", err)
	}
	if !strings.Contains(err.Error(), "ضمّن") || !strings.Contains(err.Error(), "Embed") {
		t.Fatalf("error %q does not tell the user to embed the images", err)
	}
}

// --- Store: random name, safe perms, no overwrite ---

var storedNameRe = regexp.MustCompile(`^[0-9a-f]{32}\.(svg|pdf|ai|jpg|jpeg|png)$`)

func TestStoreWritesRandomHexNameWithSafePerms(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	name, err := upload.Store(dir, svgClean, ".svg")
	if err != nil {
		t.Fatalf("Store error = %v", err)
	}
	if !storedNameRe.MatchString(name) {
		t.Fatalf("stored name %q does not match random 16-byte hex + ext", name)
	}
	if strings.Contains(name, "/") || name != filepath.Base(name) {
		t.Fatalf("stored name %q is not a bare name", name)
	}
	got, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("read stored file: %v", err)
	}
	if !bytes.Equal(got, svgClean) {
		t.Fatalf("stored content differs")
	}
	fi, err := os.Stat(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file perm = %o, want 600", fi.Mode().Perm())
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm = %o, want 700", di.Mode().Perm())
	}
}

func TestStoreSameContentDifferentNames(t *testing.T) {
	dir := t.TempDir()
	a, err := upload.Store(dir, pdfBytes, ".pdf")
	if err != nil {
		t.Fatal(err)
	}
	b, err := upload.Store(dir, pdfBytes, ".pdf")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("two stores returned same name %q", a)
	}
}

func TestStoreRejectsBadExtAndEmpty(t *testing.T) {
	dir := t.TempDir()
	for _, ext := range []string{".php", "../.svg", ".svg/../evil", "/.svg", ".svg/x", "", ".", ".exe", ".svg "} {
		if name, err := upload.Store(dir, svgClean, ext); err == nil {
			t.Fatalf("Store ext %q accepted as %q", ext, name)
		}
	}
	if _, err := upload.Store(dir, nil, ".svg"); err == nil {
		t.Fatal("Store accepted empty data")
	}
	if _, err := upload.Store("", svgClean, ".svg"); err == nil {
		t.Fatal("Store accepted empty dir")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("rejected stores wrote %d files", len(entries))
	}
}

func TestStoreAcceptsExtWithoutDotAndUppercase(t *testing.T) {
	dir := t.TempDir()
	name, err := upload.Store(dir, jpegBytes, "JPG")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, ".jpg") {
		t.Fatalf("stored name %q, want .jpg suffix", name)
	}
}

func TestContentType(t *testing.T) {
	cases := map[string]string{
		".svg":  "image/svg+xml",
		".pdf":  "application/pdf",
		".ai":   "application/pdf",
		".jpg":  "image/jpeg",
		".jpeg": "image/jpeg",
		".png":  "image/png",
		".php":  "application/octet-stream",
		"":      "application/octet-stream",
	}
	for ext, want := range cases {
		if got := upload.ContentType(ext); got != want {
			t.Errorf("ContentType(%q) = %q, want %q", ext, got, want)
		}
	}
}
