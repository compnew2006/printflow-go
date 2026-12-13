// Package pdfready is the warning-only PDF print-readiness check
// («جاهزية طباعة») run once at proof upload time.
//
// Why hand-rolled stdlib instead of pdfcpu: pdfcpu (Apache-2.0, pure
// Go) was evaluated and rejected for v1 — it is a large dependency
// with an alpha API and a wide attack surface (full xref/object
// graph, decryption, writers) for what is only ever a warning. This
// package is a tolerant scanner over the raw bytes: it never parses
// the xref table, never decompresses anything, never fails, and
// never blocks an upload or an approval. Every scan iterates
// matches one at a time under an early cap (pages, boxes, fonts,
// FontFiles, colour spaces, objects/images), so dense or
// adversarial input cannot force allocations proportional to its
// marker count, and Check recovers any panic into the same
// «تعذّر فحص» warning. A file it cannot make sense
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
	"unicode"

	"printflow-go/internal/pricing"
)

// Report is the outcome of Check. Summary is the Arabic multi-line
// text stored on the proof and shown to staff and customer alike;
// Warnings are the individual «تنبيه» lines inside it. Unchecked
// means the scan could not make sense of the file at all.
type Report struct {
	Version string
	// Pages is capped at maxPages: a dense/adversarial file with
	// more page markers than that reports Pages == maxPages with
	// PagesCapped set, and the summary says «أكتر من» instead of
	// printing an unbounded (and untrustworthy) exact count.
	Pages       int
	PagesCapped bool
	Unchecked   bool
	Warnings    []string
	Summary     string
}

const (
	// headerLine opens every summary, checked or not: the customer
	// must see, before the approve button, that this never blocks.
	headerLine = "جاهزية الطباعة (تحذير فقط — الاعتماد متاح):"
	// limitsLine keeps the partial nature of the scan explicit.
	limitsLine = "فحص جزئي من غير فتح الملف بالكامل: مش بيحسب دقة الصور الفعلية (ppi) ولا تغطية الحبر ولا ملفات الألوان (ICC) — المراجعة اليدوية قبل الطباعة لسه لازمة."

	// Early caps: every scan below iterates matches one at a time
	// and stops at its cap, so a dense/adversarial 10 MiB proof
	// (hundreds of thousands of repeated markers) can never force
	// a FindAll(-1)-sized allocation or an unbounded summary.
	// Counts past a cap are reported as approximate/capped, never
	// as exact.
	maxFonts         = 50    // distinct font names kept
	maxFontMatches   = 10000 // /BaseFont matches examined
	maxFontFiles     = maxFonts + 1
	maxImages        = 100
	maxObjects       = 20000 // indirect objects examined for images
	maxBoxesPerKind  = 200
	maxBoxMatches    = 2000 // box matches examined, all kinds
	maxColorMatches  = 10000
	maxPages         = 10000
	maxDistinctSizes = 10
	// Plausibility bounds: PDF page boxes top out at 14400pt
	// (200in) per side in the spec's implementation limits, and a
	// raster dimension past 100k px is not a print image. Values
	// outside are ignored as invalid instead of displayed.
	maxBoxSidePt     = 14400
	maxImageDim      = 100000
	maxCoordChars    = 20 // longer numeric tokens are not parsed
	maxFontNameRunes = 100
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
// that may fail the upload. A panic anywhere in the scan is
// recovered here and reported as «تعذّر فحص» — a warning, never a
// failed upload (and the caller computes this before storing the
// file, so there is no orphan to clean up either).
func Check(data []byte) (r Report) {
	defer func() {
		if recover() != nil {
			r = Report{Version: r.Version}.unchecked()
		}
	}()
	r.Version = parseVersion(data)
	return check(data, r.Version)
}

func parseVersion(data []byte) string {
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	if m := versionRe.FindSubmatch(head); m != nil {
		return string(m[1])
	}
	return ""
}

func check(data []byte, version string) Report {
	r := Report{Version: version}
	if r.Version == "" {
		return r.unchecked()
	}

	text := stripStreams(string(data))
	// Page markers, counted one match at a time and capped: the
	// (maxPages+1)-th marker only sets PagesCapped, it is not
	// counted or stored.
	forEachMatch(pageRe, text, maxPages+1, func([]string) bool {
		if r.Pages >= maxPages {
			r.PagesCapped = true
			return false
		}
		r.Pages++
		return true
	})

	boxes := map[string][]box{}
	forEachMatch(boxRe, text, maxBoxMatches, func(m []string) bool {
		if len(boxes[m[1]]) >= maxBoxesPerKind {
			return true
		}
		coords := make([]float64, 4)
		for i, tok := range m[2:6] {
			if len(tok) > maxCoordChars {
				return true // absurd numeric token: ignore the box
			}
			v, err := strconv.ParseFloat(tok, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return true
			}
			coords[i] = v
		}
		wPt, hPt := math.Abs(coords[2]-coords[0]), math.Abs(coords[3]-coords[1])
		if wPt <= 0 || hPt <= 0 || wPt > maxBoxSidePt || hPt > maxBoxSidePt {
			return true // invalid/huge box: ignore, never display
		}
		// PDF points → mm (72pt = 25.4mm).
		boxes[m[1]] = append(boxes[m[1]], box{
			wMM: wPt * 25.4 / 72,
			hMM: hPt * 25.4 / 72,
		})
		return true
	})

	fonts := distinctFonts(text)
	// Only 0 vs fewer-than-fonts vs enough matters, so counting
	// FontFiles stops at maxFontFiles instead of scanning them all.
	fontFiles := 0
	forEachMatch(fontFileRe, text, maxFontFiles, func([]string) bool {
		fontFiles++
		return true
	})
	colors := map[string]int{}
	forEachMatch(colorRe, text, maxColorMatches, func(m []string) bool {
		colors[m[1]]++
		// Everything the summary can say is already known once
		// these four have each been seen; stop early.
		return !(colors["DeviceRGB"] > 0 && colors["CalRGB"] > 0 &&
			colors["DeviceCMYK"] > 0 && colors["DeviceGray"] > 0)
	})
	images := scanImages(text)
	hasObjStm := strings.Contains(text, "/ObjStm")
	hasEncrypt := strings.Contains(text, "/Encrypt")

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
	// TrimBox/BleedBox are optional in PDF: both default to the
	// CropBox (itself defaulting to MediaBox) and page boxes are
	// inheritable from the Pages tree, so "no explicit box visible
	// in this partial scan" must not be stated as "undefined".
	if r.Pages > 0 && len(boxes["TrimBox"]) == 0 {
		warn = append(warn, "مفيش TrimBox صريح ظاهر في الفحص الجزئي — ممكن يكون موروث من مستوى أعلى أو واخد قيمة CropBox افتراضيًا، فاتأكد يدويًا إن مقاس القص النهائي هو المقصود.")
	}
	if r.Pages > 0 && len(boxes["BleedBox"]) == 0 {
		warn = append(warn, "مفيش BleedBox صريح ظاهر في الفحص الجزئي — ممكن يكون موروث أو واخد قيمة CropBox افتراضيًا (يعني من غير هالك زيادة)، فلو التصميم واصل لحافة القص اتأكد إن فيه هالك كفاية عشان ما يظهرش خط أبيض.")
	}
	warn = append(warn, fontWarnings(fonts, fontFiles)...)
	if colors["DeviceRGB"] > 0 || colors["CalRGB"] > 0 {
		warn = append(warn, "يبدو إن فيه ألوان RGB ظاهرة في الملف — الطباعة CMYK، والألوان ممكن تتغيّر عند التحويل. الأفضل تصدير الملف CMYK.")
	}
	rgbImages := 0
	for _, im := range images {
		if im.colorSpace == "DeviceRGB" || im.colorSpace == "CalRGB" {
			rgbImages++
		}
	}
	if rgbImages > 0 {
		// Dual agreement: «2 صورتان ظاهرتان … حوّلهما»; singular and
		// non-human plural take «ظاهرة … حوّلها».
		shown, convert := "ظاهرة", "حوّلها"
		if rgbImages == 2 {
			shown, convert = "ظاهرتان", "حوّلهما"
		}
		warn = append(warn, fmt.Sprintf("يبدو إن فيه %s %s بألوان RGB جوه الملف — %s CMYK قبل الطباعة عشان اللون ما يتغيّرش.", pricing.ArabicCountLabel(rgbImages, "صورة", "صورتان", "صور"), shown, convert))
	}
	if hasEncrypt {
		warn = append(warn, "يبدو إن الملف محمي أو مشفر (فيه إشارة /Encrypt ظاهرة) — ممكن يرفض يفتح في برامج الطباعة، اتأكد إنه بيفتح من غير كلمة سر.")
	}
	if hasObjStm {
		warn = append(warn, "الملف بيستخدم ضغط كائنات (object streams)، فجزء من بياناته مش ظاهر للفحص الجزئي ده — عدد الصفحات والخطوط والصور اللي فوق تقريبي وممكن يكون أقل من الحقيقي.")
	}
	r.Warnings = warn
	r.Summary = r.render(boxes, colors, images, hasObjStm)
	return r
}

// forEachMatch calls fn for each match of re in text, one at a
// time via FindStringSubmatchIndex on the remaining tail, stopping
// after limit matches or when fn returns false. It never builds
// the full match list, so dense input cannot force an allocation
// proportional to the match count; group strings are substrings
// of text, not copies.
func forEachMatch(re *regexp.Regexp, text string, limit int, fn func(groups []string) bool) {
	pos := 0
	for n := 0; n < limit && pos <= len(text); n++ {
		loc := re.FindStringSubmatchIndex(text[pos:])
		if loc == nil {
			return
		}
		groups := make([]string, len(loc)/2)
		for i := range groups {
			if loc[2*i] >= 0 {
				groups[i] = text[pos+loc[2*i] : pos+loc[2*i+1]]
			}
		}
		if !fn(groups) {
			return
		}
		advance := loc[1]
		if advance <= 0 {
			advance = 1
		}
		pos += advance
	}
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

func (r Report) render(boxes map[string][]box, colors map[string]int, images []imageInfo, approx bool) string {
	var b strings.Builder
	b.WriteString(headerLine + "\n")
	facts := []string{"إصدار PDF: " + r.Version}
	if r.Pages > 0 {
		pages := fmt.Sprintf("الصفحات: %d", r.Pages)
		if r.PagesCapped {
			pages = fmt.Sprintf("الصفحات: أكتر من %d (العدد اتقصّ عند الحد ده في الفحص)", r.Pages)
		} else if approx {
			pages = fmt.Sprintf("الصفحات: حوالي %d (تقريبي)", r.Pages)
		}
		facts = append(facts, pages)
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
		facts = append(facts, "فيه إشارة لألوان CMYK ظاهرة (مناسبة للطباعة غالبًا)")
	}
	if colors["DeviceGray"] > 0 {
		facts = append(facts, "فيه إشارة لتدرّج رمادي ظاهرة (DeviceGray)")
	}
	if len(images) > 0 {
		parts := make([]string, 0, len(images))
		for i, im := range images {
			if i == 5 {
				parts = append(parts, "و"+pricing.ArabicCountLabel(len(images)-5, "صورة", "صورتان", "صور")+" كمان")
				break
			}
			if im.width > 0 && im.height > 0 {
				parts = append(parts, fmt.Sprintf("%d×%d بكسل", im.width, im.height))
			} else {
				parts = append(parts, "صورة بأبعاد مش معروفة")
			}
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
// #xx escapes decoded, control characters removed), sorted,
// capped. Matches are examined one at a time up to maxFontMatches
// and collection stops at maxFonts distinct names, so a file
// repeating /BaseFont hundreds of thousands of times costs a
// bounded scan, not a full match list.
func distinctFonts(text string) []string {
	seen := map[string]bool{}
	var fonts []string
	forEachMatch(baseFontRe, text, maxFontMatches, func(m []string) bool {
		raw := m[1]
		if len(raw) > 4*maxFontNameRunes {
			raw = raw[:4*maxFontNameRunes]
		}
		name := sanitizeFontName(decodeName(raw))
		if i := strings.Index(name, "+"); i == 6 { // subset tag ABCDEF+
			name = name[i+1:]
		}
		if name == "" || seen[name] {
			return true
		}
		seen[name] = true
		fonts = append(fonts, name)
		return len(fonts) < maxFonts
	})
	sort.Strings(fonts)
	return fonts
}

// sanitizeFontName makes a decoded /BaseFont name safe to store
// and display: invalid UTF-8 is dropped, control and bidi-format
// characters (which a #xx escape can smuggle in, e.g. #0A for a
// newline that would forge extra summary lines) are removed, and
// the name is capped in runes.
func sanitizeFontName(name string) string {
	name = strings.ToValidUTF8(name, "")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (r >= '\u202a' && r <= '\u202e') ||
			(r >= '\u2066' && r <= '\u2069') {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if runes := []rune(name); len(runes) > maxFontNameRunes {
		name = string(runes[:maxFontNameRunes])
	}
	return name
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
// Objects are examined one at a time up to maxObjects and images
// kept up to maxImages; absurd dimensions are ignored (reported
// as unknown) instead of displayed.
func scanImages(text string) []imageInfo {
	var images []imageInfo
	forEachMatch(objectRe, text, maxObjects, func(m []string) bool {
		body := m[1]
		if !imageRe.MatchString(body) {
			return true
		}
		im := imageInfo{
			width:  imageDim(widthRe, body),
			height: imageDim(heightRe, body),
		}
		if c := colorRe.FindStringSubmatch(body); c != nil {
			im.colorSpace = c[1]
		}
		images = append(images, im)
		return len(images) < maxImages
	})
	return images
}

// imageDim returns a plausible pixel dimension from a dictionary,
// or 0 (unknown) for a missing, unparseable or absurd value.
func imageDim(re *regexp.Regexp, body string) int {
	m := re.FindStringSubmatch(body)
	if m == nil || len(m[1]) > maxCoordChars {
		return 0
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v <= 0 || v > maxImageDim {
		return 0
	}
	return v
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
			if len(out) >= maxDistinctSizes {
				break
			}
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
