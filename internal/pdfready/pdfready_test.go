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

// Dense/adversarial input: hundreds of thousands of repeated
// markers must hit the early caps — capped page count, bounded
// summary — instead of a match list proportional to the input.
func TestCheckDenseMatchesBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("%PDF-1.7\n")
	b.WriteString(strings.Repeat("/Type /Page ", 50000))
	b.WriteString(strings.Repeat("/BaseFont /DenseFont ", 30000))
	b.WriteString(strings.Repeat("/DeviceRGB ", 30000))
	b.WriteString(strings.Repeat("/FontFile2 ", 20000))
	b.WriteString(strings.Repeat("/MediaBox [0 0 595.28 841.89] ", 20000))
	b.WriteString(strings.Repeat("1 0 obj << /Subtype /Image /Width 10 /Height 10 /ColorSpace /DeviceRGB >> endobj\n", 20000))
	b.WriteString("\n%%EOF\n")
	r := pdfready.Check([]byte(b.String()))
	if r.Unchecked {
		t.Fatalf("Unchecked = true for dense input; summary: %s", r.Summary)
	}
	if !r.PagesCapped || r.Pages != 10000 {
		t.Fatalf("pages = %d capped=%v, want capped at 10000", r.Pages, r.PagesCapped)
	}
	if !strings.Contains(r.Summary, "أكتر من 10000") {
		t.Fatalf("summary does not cap displayed page count:\n%s", r.Summary)
	}
	if len(r.Summary) > 5000 {
		t.Fatalf("summary length = %d, want bounded (<5000):\n%s", len(r.Summary), r.Summary)
	}
	if len(r.Warnings) > 20 {
		t.Fatalf("warnings = %d, want bounded", len(r.Warnings))
	}
}

func TestCheckObjStmAndEncryptApproximateProbabilistic(t *testing.T) {
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+
			" /TrimBox [0 0 595.28 841.89] /BleedBox [0 0 595.28 841.89] >>",
		"<< /Type /ObjStm /N 5 /First 40 /Length 4 >>\nstream\nxxxx\nendstream",
		"<< /Encrypt 6 0 R /Root 1 0 R >>",
		"<< /Filter /Standard /V 2 /R 3 >>",
	)
	r := pdfready.Check(data)
	joined := strings.Join(r.Warnings, "\n")
	// Counts are approximate when object streams hide dictionaries.
	if !strings.Contains(r.Summary, "حوالي 1") || !strings.Contains(joined, "تقريبي") {
		t.Fatalf("ObjStm counts not marked approximate:\n%s", r.Summary)
	}
	// /Encrypt evidence is probabilistic, never a flat claim.
	if !strings.Contains(joined, "يبدو إن الملف محمي أو مشفر") {
		t.Fatalf("Encrypt warning missing/not probabilistic:\n%s", joined)
	}
}

func TestCheckPartialFontEmbedding(t *testing.T) {
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+
			" /TrimBox [0 0 595.28 841.89] /BleedBox [0 0 595.28 841.89] >>",
		"<< /Type /Font /Subtype /TrueType /BaseFont /Cairo-Regular >>",
		"<< /Type /Font /Subtype /TrueType /BaseFont /Amiri-Bold >>",
		"<< /Type /FontDescriptor /FontName /Cairo-Regular /FontFile2 7 0 R >>",
		"<< /Length 4 >>\nstream\nxxxx\nendstream",
	)
	r := pdfready.Check(data)
	joined := strings.Join(r.Warnings, "\n")
	if !strings.Contains(joined, "بعض الخطوط ممكن تكون مش مضمّنة") {
		t.Fatalf("partial embedding (2 fonts, 1 FontFile) not warned:\n%s", r.Summary)
	}
}

func TestCheckStandard14NeedsNoEmbedding(t *testing.T) {
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+
			" /TrimBox [0 0 595.28 841.89] /BleedBox [0 0 595.28 841.89]"+
			" /Resources << /ColorSpace << /CS1 /DeviceCMYK >> >> >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Times-Roman >>",
	)
	r := pdfready.Check(data)
	if len(r.Warnings) != 0 {
		t.Fatalf("standard-14 fonts warned: %v\n%s", r.Warnings, r.Summary)
	}
	// CMYK presence is probabilistic too («غالبًا»), not a guarantee
	// that everything in the file is CMYK.
	if !strings.Contains(r.Summary, "غالبًا") {
		t.Fatalf("CMYK wording not probabilistic:\n%s", r.Summary)
	}
}

// Missing Trim/Bleed wording must admit the PDF defaults
// (CropBox, inheritance) instead of claiming they are undefined.
func TestCheckTrimBleedWordingAdmitsDefaults(t *testing.T) {
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+" >>",
	)
	r := pdfready.Check(data)
	joined := strings.Join(r.Warnings, "\n")
	for _, want := range []string{"TrimBox صريح", "BleedBox صريح", "CropBox", "موروث", "افتراضيًا"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Trim/Bleed warning missing %q:\n%s", want, joined)
		}
	}
	for _, banned := range []string{"مش معرّف", "مش معرّفة"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("Trim/Bleed warning still claims undefined (%q):\n%s", banned, joined)
		}
	}
}

// A #xx escape must not smuggle control characters (newline, ESC)
// into the stored summary via a font name.
func TestCheckFontNameControlCharsSanitized(t *testing.T) {
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R "+a4Media+
			" /TrimBox [0 0 595.28 841.89] /BleedBox [0 0 595.28 841.89] >>",
		"<< /Type /Font /Subtype /TrueType /BaseFont /Evil#0A#1BFont >>",
	)
	r := pdfready.Check(data)
	if strings.ContainsRune(r.Summary, '\x1b') {
		t.Fatalf("summary contains ESC from font name:\n%q", r.Summary)
	}
	if strings.Contains(r.Summary, "Evil\n") {
		t.Fatalf("font name forged a summary line:\n%q", r.Summary)
	}
	if !strings.Contains(r.Summary, "EvilFont") {
		t.Fatalf("sanitized font name missing:\n%s", r.Summary)
	}
}

// Absurd box/dimension values are ignored, never displayed.
func TestCheckHugeBoxAndDimensionIgnored(t *testing.T) {
	data := handPDF("1.7",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 99999999 99999999] >>",
		"<< /Type /XObject /Subtype /Image /Width 999999999 /Height 10"+
			" /ColorSpace /DeviceCMYK /Length 4 >>\nstream\nxxxx\nendstream",
	)
	r := pdfready.Check(data)
	if strings.Contains(r.Summary, "99999999") || strings.Contains(r.Summary, "999999999") {
		t.Fatalf("huge values displayed:\n%s", r.Summary)
	}
	if !strings.Contains(r.Summary, "أبعاد مش معروفة") {
		t.Fatalf("huge image dimension not reported unknown:\n%s", r.Summary)
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "تعذّر قراءة مقاس الصفحة") {
		t.Fatalf("huge MediaBox not treated as unreadable:\n%s", r.Summary)
	}
}

// Arabic count forms for image counts: 7 RGB images → «7 صور» in the
// warning and «و2 صورتان كمان» in the summary overflow.
func TestCheckImageCountArabicForms(t *testing.T) {
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R " + a4Media + " >>",
	}
	for i := 0; i < 7; i++ {
		objects = append(objects, "<< /Type /XObject /Subtype /Image /Width 100 /Height 100"+
			" /ColorSpace /DeviceRGB /Length 4 >>\nstream\nxxxx\nendstream")
	}
	r := pdfready.Check(handPDF("1.4", objects...))
	if joined := strings.Join(r.Warnings, "\n"); !strings.Contains(joined, "7 صور") {
		t.Fatalf("warnings missing «7 صور»:\n%s", joined)
	}
	if !strings.Contains(r.Summary, "و2 صورتان كمان") {
		t.Fatalf("summary missing «و2 صورتان كمان»:\n%s", r.Summary)
	}
}

// Dual agreement in the RGB-image warning: 2 images take «ظاهرتان»
// and «حوّلهما»; singular/plural keep «ظاهرة»/«حوّلها».
func TestCheckRGBImageWarningAgreement(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{1, "فيه 1 صورة ظاهرة بألوان RGB جوه الملف — حوّلها CMYK"},
		{2, "فيه 2 صورتان ظاهرتان بألوان RGB جوه الملف — حوّلهما CMYK"},
		{7, "فيه 7 صور ظاهرة بألوان RGB جوه الملف — حوّلها CMYK"},
		{11, "فيه 11 صورة ظاهرة بألوان RGB جوه الملف — حوّلها CMYK"},
	} {
		objects := []string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R " + a4Media + " >>",
		}
		for i := 0; i < tc.n; i++ {
			objects = append(objects, "<< /Type /XObject /Subtype /Image /Width 100 /Height 100"+
				" /ColorSpace /DeviceRGB /Length 4 >>\nstream\nxxxx\nendstream")
		}
		r := pdfready.Check(handPDF("1.4", objects...))
		if joined := strings.Join(r.Warnings, "\n"); !strings.Contains(joined, tc.want) {
			t.Fatalf("n=%d warnings missing %q:\n%s", tc.n, tc.want, joined)
		}
	}
}
