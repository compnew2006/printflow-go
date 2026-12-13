// Package pdfready is the warning-only PDF print-readiness check
// («جاهزية طباعة») run once at proof upload time.
//
// Why hand-rolled stdlib instead of pdfcpu: pdfcpu (Apache-2.0, pure
// Go) was evaluated and rejected for v1 — it is a large dependency
// with an alpha API and a wide attack surface (full xref/object
// graph, decryption, writers) for what is only ever a warning. This
// package is a tolerant scanner over the raw bytes: it never parses
// the xref table, never decompresses anything, never fails, and
// never blocks an upload or an approval. A file it cannot make sense
// of yields Unchecked with «تعذّر فحص جاهزية الطباعة» and the proof
// flows on exactly as before.
//
// What v1 checks (all from uncompressed dictionaries; stream bodies
// are stripped first so content text cannot false-positive):
//   - header version (%PDF-x.y) and the %%EOF end marker;
//   - page count (/Type /Page objects);
//   - MediaBox / TrimBox / BleedBox sizes in mm, warning on a
//     missing TrimBox/BleedBox or mixed page sizes;
//   - fonts: /BaseFont names vs visible /FontFile{,2,3} embedding
//     evidence (wording stays probabilistic — «يبدو/ممكن» — because a
//     scan that cannot see a FontFile does not prove none exists);
//   - colour spaces: DeviceRGB warns, DeviceCMYK is fine;
//   - image XObjects: pixel dimensions + colour space (RGB warns).
//
// Deferred (documented limits, not silently absent): effective ppi
// (needs the content-stream placement matrix), compressed object
// streams / xref streams (dictionaries hidden inside FlateDecode
// object streams are invisible to this scan — noted in the summary
// when /ObjStm is seen), ICC profiles and output intents, total ink
// coverage, overprint and transparency. The summary says the check
// is partial so nobody mistakes it for a preflight pass.
package pdfready

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Report is the outcome of Check. Summary is the Arabic multi-line
// text stored on the proof and shown to staff and customer alike;
// Warnings are the individual «تنبيه» lines inside it. Unchecked
// means the scan could not make sense of the file at all.
type Report struct {
	Version   string
	Pages     int
	Unchecked bool
	Warnings  []string
	Summary   string
}

const (
	// headerLine opens every summary, checked or not: the customer
	// must see, before the approve button, that this never blocks.
	headerLine = "جاهزية الطباعة (تحذير فقط — الاعتماد متاح):"
	// limitsLine keeps the partial nature of the scan explicit.
	limitsLine = "فحص جزئي من غير فتح الملف بالكامل: مش بيحسب دقة الصور الفعلية (ppi) ولا تغطية الحبر ولا ملفات الألوان (ICC) — المراجعة اليدوية قبل الطباعة لسه لازمة."

	maxFonts  = 50
	maxImages = 100
	maxBoxes  = 200
)

var (
	versionRe  = regexp.MustCompile(`%PDF-(\d+\.\d+)`)
	pageRe     = regexp.MustCompile(`/Type\s*/Page([^A-Za-z]|$)`)
	boxRe      = regexp.MustCompile(`/(MediaBox|TrimBox|BleedBox)\s*\[\s*(-?[\d.]+)\s+(-?[\d.]+)\s+(-?[\d.]+)\s+(-?[\d.]+)\s*\]`)
	baseFontRe = regexp.MustCompile(`/BaseFont\s*/([^\s/<>\[\](){}%]+)`)
	fontFileRe = regexp.MustCompile(`/FontFile[23]?([^A-Za-z0-9]|$)`)
	imageRe    = regexp.MustCompile(`/Subtype\s*/Image([^A-Za-z]|$)`)
	widthRe    = regexp.MustCompile(`/Width\s+(\d+)`)
	heightRe   = regexp.MustCompile(`/Height\s+(\d+)`)
	colorRe    = regexp.MustCompile(`/(DeviceRGB|DeviceCMYK|DeviceGray|CalRGB|CalGray|ICCBased|Lab|Separation|DeviceN)([^A-Za-z]|$)`)
	objectRe   = regexp.MustCompile(`(?s)\d+\s+\d+\s+obj\b(.*?)endobj`)
)

// standard14 fonts ship with every PDF reader and need no embedding.
var standard14 = map[string]bool{
	"Helvetica": true, "Helvetica-Bold": true, "Helvetica-Oblique": true,
	"Helvetica-BoldOblique": true, "Times-Roman": true, "Times-Bold": true,
	"Times-Italic": true, "Times-BoldItalic": true, "Courier": true,
	"Courier-Bold": true, "Courier-Oblique": true, "Courier-BoldOblique": true,
	"Symbol": true, "ZapfDingbats": true,
}

type box struct{ wMM, hMM float64 }

func (b box) String() string { return trimNum(b.wMM) + "×" + trimNum(b.hMM) + " مم" }

// trimNum formats mm with at most one decimal (210, not 210.0).
func trimNum(v float64) string {
	s := strconv.FormatFloat(math.Round(v*10)/10, 'f', 1, 64)
	return strings.TrimSuffix(s, ".0")
}

// Check scans data (a .pdf/.ai proof already size-capped and
// magic-checked by the upload pipeline) and always returns a
// Report. It has no error return on purpose: there is no outcome
// that may fail the upload.
func Check(data []byte) Report {
	r := Report{}
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	if m := versionRe.FindSubmatch(head); m != nil {
		r.Version = string(m[1])
	}
	if r.Version == "" {
		return r.unchecked()
	}

	text := stripStreams(string(data))
	r.Pages = len(pageRe.FindAllString(text, -1))

	boxes := map[string][]box{}
	for _, m := range boxRe.FindAllStringSubmatch(text, maxBoxes) {
		x1, _ := strconv.ParseFloat(m[2], 64)
		y1, _ := strconv.ParseFloat(m[3], 64)
		x2, _ := strconv.ParseFloat(m[4], 64)
		y2, _ := strconv.ParseFloat(m[5], 64)
		// PDF points → mm (72pt = 25.4mm).
		boxes[m[1]] = append(boxes[m[1]], box{
			wMM: math.Abs(x2-x1) * 25.4 / 72,
			hMM: math.Abs(y2-y1) * 25.4 / 72,
		})
	}

	fonts := distinctFonts(text)
	fontFiles := len(fontFileRe.FindAllString(text, -1))
	colors := map[string]int{}
	for _, m := range colorRe.FindAllStringSubmatch(text, -1) {
		colors[m[1]]++
	}
	images := scanImages(text)

	// Nothing recognisable at all (no pages, boxes, fonts or colour
	// spaces): say so instead of inventing a clean bill of health.
	if r.Pages == 0 && len(boxes) == 0 && len(fonts) == 0 && len(colors) == 0 {
		return r.unchecked()
	}

	var warn []string
	if !hasEOF(data) {
		warn = append(warn, "الملف ممكن يكون ناقص أو مقطوع (مفيش علامة نهاية PDF ‏%%EOF‏ في آخره) — اتأكد إنه اتصدّر كامل.")
	}
	if r.Pages == 0 {
		warn = append(warn, "تعذّر تحديد عدد الصفحات من الفحص الجزئي ده — راجع الملف يدويًا.")
	}
	if len(boxes["MediaBox"]) == 0 && r.Pages > 0 {
		warn = append(warn, "تعذّر قراءة مقاس الصفحة (MediaBox مش ظاهر في الفحص الجزئي).")
	}
	if sizes := distinctSizes(boxes["MediaBox"]); len(sizes) > 1 {
		warn = append(warn, "الصفحات بمقاسات مختلفة ("+joinBoxes(sizes)+") — اتأكد إن ده مقصود قبل الطباعة.")
	}
	if r.Pages > 0 && len(boxes["TrimBox"]) == 0 {
		warn = append(warn, "مفيش TrimBox ظاهر (مقاس القص النهائي مش معرّف) — المطبعة هتخمّن مقاس القص من مقاس الصفحة.")
	}
	if r.Pages > 0 && len(boxes["BleedBox"]) == 0 {
		warn = append(warn, "مفيش BleedBox ظاهر (منطقة الهالك/النزيف مش معرّفة) — لو التصميم واصل لحافة القص ممكن يظهر خط أبيض.")
	}
	warn = append(warn, fontWarnings(fonts, fontFiles)...)
	if colors["DeviceRGB"] > 0 || colors["CalRGB"] > 0 {
		warn = append(warn, "فيه ألوان RGB في الملف — الطباعة CMYK، والألوان ممكن تتغيّر عند التحويل. الأفضل تصدير الملف CMYK.")
	}
	rgbImages := 0
	for _, im := range images {
		if im.colorSpace == "DeviceRGB" || im.colorSpace == "CalRGB" {
			rgbImages++
		}
	}
	if rgbImages > 0 {
		warn = append(warn, fmt.Sprintf("فيه %d صورة بألوان RGB جوه الملف — حوّلها CMYK قبل الطباعة عشان اللون ما يتغيّرش.", rgbImages))
	}
	if strings.Contains(text, "/Encrypt") {
		warn = append(warn, "الملف محمي بكلمة سر (مشفر) — ممكن يرفض يفتح في برامج الطباعة.")
	}
	if strings.Contains(text, "/ObjStm") {
		warn = append(warn, "الملف بيستخدم ضغط كائنات (object streams)، فجزء من بياناته مش ظاهر للفحص الجزئي ده — النتيجة تقريبية.")
	}
	r.Warnings = warn
	r.Summary = r.render(boxes, colors, images)
	return r
}

func (r Report) unchecked() Report {
	r.Unchecked = true
	r.Warnings = []string{"تعذّر فحص جاهزية الطباعة — الملف اترفع عادي، راجعه يدويًا قبل الطباعة."}
	version := ""
	if r.Version != "" {
		version = " (إصدار PDF: " + r.Version + ")"
	}
	r.Summary = headerLine + "\n" + r.Warnings[0] + version + "\n" + limitsLine
	return r
}

func (r Report) render(boxes map[string][]box, colors map[string]int, images []imageInfo) string {
	var b strings.Builder
	b.WriteString(headerLine + "\n")
	facts := []string{"إصدار PDF: " + r.Version}
	if r.Pages > 0 {
		facts = append(facts, fmt.Sprintf("الصفحات: %d", r.Pages))
	}
	if sizes := distinctSizes(boxes["MediaBox"]); len(sizes) > 0 {
		facts = append(facts, "مقاس الصفحة: "+joinBoxes(sizes))
	}
	if sizes := distinctSizes(boxes["TrimBox"]); len(sizes) > 0 {
		facts = append(facts, "مقاس القص (TrimBox): "+joinBoxes(sizes))
	}
	if sizes := distinctSizes(boxes["BleedBox"]); len(sizes) > 0 {
		facts = append(facts, "الهالك (BleedBox): "+joinBoxes(sizes))
	}
	if colors["DeviceCMYK"] > 0 {
		facts = append(facts, "فيه ألوان CMYK (مناسبة للطباعة)")
	}
	if colors["DeviceGray"] > 0 {
		facts = append(facts, "فيه تدرّج رمادي (DeviceGray)")
	}
	if len(images) > 0 {
		parts := make([]string, 0, len(images))
		for i, im := range images {
			if i == 5 {
				parts = append(parts, fmt.Sprintf("و%d صورة كمان", len(images)-5))
				break
			}
			parts = append(parts, fmt.Sprintf("%d×%d بكسل", im.width, im.height))
		}
		facts = append(facts, "صور: "+strings.Join(parts, "، "))
	}
	b.WriteString(strings.Join(facts, " — ") + "\n")
	if len(r.Warnings) == 0 {
		b.WriteString("مفيش تنبيهات ظاهرة من الفحص الجزئي ده.\n")
	}
	for _, w := range r.Warnings {
		b.WriteString("تنبيه: " + w + "\n")
	}
	b.WriteString(limitsLine)
	return b.String()
}

func hasEOF(data []byte) bool {
	tail := data
	if len(tail) > 4096 {
		tail = tail[len(tail)-4096:]
	}
	return strings.Contains(string(tail), "%%EOF")
}

// stripStreams removes stream…endstream bodies so binary/compressed
// content (and text drawn on the page) is never mistaken for
// dictionaries. The dictionary preceding a stream stays.
func stripStreams(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "stream")
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		// "endstream" contains "stream": only treat a standalone
		// keyword (preceded by whitespace/> and followed by EOL).
		if i > 0 && !isSpaceOrGT(s[i-1]) {
			b.WriteString(s[:i+len("stream")])
			s = s[i+len("stream"):]
			continue
		}
		rest := s[i+len("stream"):]
		if !strings.HasPrefix(rest, "\n") && !strings.HasPrefix(rest, "\r") {
			b.WriteString(s[:i+len("stream")])
			s = rest
			continue
		}
		b.WriteString(s[:i])
		end := strings.Index(rest, "endstream")
		if end < 0 {
			return b.String() // truncated stream: drop the tail
		}
		s = rest[end+len("endstream"):]
	}
}

func isSpaceOrGT(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '>'
}

// distinctFonts returns display names (subset prefix stripped,
// #xx escapes decoded), sorted, capped.
func distinctFonts(text string) []string {
	seen := map[string]bool{}
	var fonts []string
	for _, m := range baseFontRe.FindAllStringSubmatch(text, -1) {
		name := decodeName(m[1])
		if i := strings.Index(name, "+"); i == 6 { // subset tag ABCDEF+
			name = name[i+1:]
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		fonts = append(fonts, name)
		if len(fonts) >= maxFonts {
			break
		}
	}
	sort.Strings(fonts)
	return fonts
}

func decodeName(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func fontWarnings(fonts []string, fontFiles int) []string {
	var custom []string
	for _, f := range fonts {
		if !standard14[f] {
			custom = append(custom, f)
		}
	}
	if len(custom) == 0 {
		return nil
	}
	names := strings.Join(custom, "، ")
	if len([]rune(names)) > 200 {
		names = string([]rune(names)[:200]) + "…"
	}
	switch {
	case fontFiles == 0:
		return []string{fmt.Sprintf(
			"يبدو إن الخطوط مش مضمّنة في الملف (%s) — مفيش ملفات خطوط مضمّنة ظاهرة في الفحص، فالنص ممكن يتبدّل بخط تاني عند الطباعة. ضمّن الخطوط أو حوّلها لـ outlines.",
			names)}
	case fontFiles < len(custom):
		return []string{fmt.Sprintf(
			"بعض الخطوط ممكن تكون مش مضمّنة (%s) — ملفات الخطوط المضمّنة الظاهرة أقل من عدد الخطوط، فاتأكد يدويًا.",
			names)}
	}
	return nil
}

type imageInfo struct {
	width, height int
	colorSpace    string
}

// scanImages reads image XObject dictionaries object by object so
// Width/Height/ColorSpace are taken from the image's own dictionary,
// not a neighbour's. Files whose objects are compressed yield none.
func scanImages(text string) []imageInfo {
	var images []imageInfo
	for _, m := range objectRe.FindAllStringSubmatch(text, -1) {
		body := m[1]
		if !imageRe.MatchString(body) {
			continue
		}
		im := imageInfo{}
		if w := widthRe.FindStringSubmatch(body); w != nil {
			im.width, _ = strconv.Atoi(w[1])
		}
		if h := heightRe.FindStringSubmatch(body); h != nil {
			im.height, _ = strconv.Atoi(h[1])
		}
		if c := colorRe.FindStringSubmatch(body); c != nil {
			im.colorSpace = c[1]
		}
		images = append(images, im)
		if len(images) >= maxImages {
			break
		}
	}
	return images
}

func distinctSizes(list []box) []box {
	var out []box
	for _, b := range list {
		found := false
		for _, o := range out {
			if math.Abs(o.wMM-b.wMM) < 0.5 && math.Abs(o.hMM-b.hMM) < 0.5 {
				found = true
				break
			}
		}
		if !found {
			out = append(out, b)
		}
	}
	return out
}

func joinBoxes(list []box) string {
	parts := make([]string, len(list))
	for i, b := range list {
		parts[i] = b.String()
	}
	return strings.Join(parts, "، ")
}
