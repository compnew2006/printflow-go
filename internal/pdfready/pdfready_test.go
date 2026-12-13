package pdfready_test

import (
	"strings"
	"testing"

	"printflow-go/internal/pdfready"
)

// handPDF builds a minimal uncompressed PDF from raw indirect-object
// bodies. Offsets/xref are deliberately fake: the checker is a
// tolerant scanner, never a validating parser, and must not depend
// on a correct xref table.
func handPDF(version string, objects ...string) []byte {
	var b strings.Builder
	b.WriteString("%PDF-" + version + "\n")
	for i, obj := range objects {
		b.WriteString(strings.Repeat("", 0))
		b.WriteString(itoa(i+1) + " 0 obj\n" + obj + "\nendobj\n")
	}
	b.WriteString("trailer << /Root 1 0 R >>\n%%EOF\n")
	return []byte(b.String())
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// A4 in points is 595.28 x 841.89.
const a4Media = "/MediaBox [0 0 595.28 841.89]"

func TestCheckCleanCMYKEmbeddedTrimBleed(t *testing.T) {
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+
			" /TrimBox [8.5 8.5 586.78 833.39] /BleedBox [0 0 595.28 841.89]"+
			" /Resources << /ColorSpace << /CS1 /DeviceCMYK >> >> >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /ABCDEF+Cairo-Regular"+
			" /FontDescriptor 5 0 R >>",
		"<< /Type /FontDescriptor /FontName /ABCDEF+Cairo-Regular /FontFile2 6 0 R >>",
		"<< /Length 4 >>\nstream\nxxxx\nendstream",
	)
	r := pdfready.Check(data)
	if r.Unchecked {
		t.Fatalf("Unchecked = true, want false; summary: %s", r.Summary)
	}
	if r.Version != "1.7" || r.Pages != 1 {
		t.Fatalf("version/pages = %q/%d, want 1.7/1", r.Version, r.Pages)
	}
	if len(r.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none; summary: %s", r.Warnings, r.Summary)
	}
	for _, want := range []string{"جاهزية الطباعة", "تحذير فقط — الاعتماد متاح", "210", "297", "CMYK"} {
		if !strings.Contains(r.Summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, r.Summary)
		}
	}
}

func TestCheckWarnsMissingTrimBleedRGBUnembeddedFont(t *testing.T) {
	data := handPDF("1.4",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+
			" /Resources << /ColorSpace << /CS1 /DeviceRGB >>"+
			" /XObject << /Im1 5 0 R >> >> >>",
		"<< /Type /Font /Subtype /TrueType /BaseFont /ArialMT >>",
		"<< /Type /XObject /Subtype /Image /Width 2480 /Height 3508"+
			" /ColorSpace /DeviceRGB /BitsPerComponent 8 /Length 4 >>\nstream\nxxxx\nendstream",
	)
	r := pdfready.Check(data)
	if r.Unchecked {
		t.Fatalf("Unchecked = true, want false; summary: %s", r.Summary)
	}
	joined := strings.Join(r.Warnings, "\n")
	if !strings.Contains(r.Summary, "2480×3508") {
		t.Fatalf("summary missing image dimensions:\n%s", r.Summary)
	}
	for _, want := range []string{"TrimBox", "BleedBox", "RGB", "خط"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings missing %q:\n%s\nsummary:\n%s", want, joined, r.Summary)
		}
	}
	// Font wording must stay probabilistic: absence of a visible
	// FontFile in a tolerant scan is not proof of no embedding.
	if !strings.Contains(joined, "يبدو") && !strings.Contains(joined, "ممكن") {
		t.Fatalf("font warning not probabilistic:\n%s", joined)
	}
}

func TestCheckMixedPageSizesAndMissingEOF(t *testing.T) {
	data := handPDF("1.6",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+" /TrimBox [0 0 595.28 841.89] /BleedBox [0 0 595.28 841.89] >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 297.64 420.94] /TrimBox [0 0 297.64 420.94] /BleedBox [0 0 297.64 420.94] >>",
	)
	// Truncate the %%EOF marker: possibly-incomplete file.
	data = data[:len(data)-len("%%EOF\n")]
	r := pdfready.Check(data)
	if r.Pages != 2 {
		t.Fatalf("pages = %d, want 2; summary: %s", r.Pages, r.Summary)
	}
	joined := strings.Join(r.Warnings, "\n")
	if !strings.Contains(joined, "مقاسات") {
		t.Fatalf("no mixed-size warning:\n%s", joined)
	}
	if !strings.Contains(joined, "%%EOF") {
		t.Fatalf("no missing-EOF warning:\n%s", joined)
	}
}

func TestCheckCorruptNeverFails(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":        {},
		"not pdf":      []byte("hello world, not a pdf at all"),
		"header only":  []byte("%PDF-1.4\n"),
		"garbage body": []byte("%PDF-1.4\n\x00\x01\x02 binary junk %%EOF"),
		"truncated":    []byte("%PDF-2.0\n1 0 obj << /Type /Page /MediaBox [0 0"),
	} {
		r := pdfready.Check(data) // must not panic, must not error
		if !strings.Contains(r.Summary, "تحذير فقط — الاعتماد متاح") {
			t.Fatalf("%s: summary missing warning-only line:\n%s", name, r.Summary)
		}
		if name != "truncated" && !r.Unchecked {
			t.Fatalf("%s: Unchecked = false, want true; summary:\n%s", name, r.Summary)
		}
		if r.Unchecked && !strings.Contains(r.Summary, "تعذّر فحص جاهزية الطباعة") {
			t.Fatalf("%s: unchecked summary missing تعذّر line:\n%s", name, r.Summary)
		}
	}
}

func TestCheckStreamContentDoesNotFalsePositive(t *testing.T) {
	// Text inside a content stream mentioning DeviceRGB / BaseFont
	// must not be read as dictionaries.
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+
			" /TrimBox [0 0 595.28 841.89] /BleedBox [0 0 595.28 841.89]"+
			" /Resources << /ColorSpace << /CS1 /DeviceCMYK >> >> /Contents 4 0 R >>",
		"<< /Length 60 >>\nstream\nBT (/DeviceRGB /BaseFont /Fake) Tj ET\nendstream",
	)
	r := pdfready.Check(data)
	if len(r.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none (stream text leaked); summary:\n%s", r.Warnings, r.Summary)
	}
}
