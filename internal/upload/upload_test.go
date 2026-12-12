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
