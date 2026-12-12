// Package barcode is the scan-code format and the measured-labour
// rule (Stage 10, Task F9).
//
// Two code kinds, both carrying the record's 24-hex public id (the
// same id every public_id column already holds — 12 random bytes,
// hex-encoded):
//
//	JOB-<24-hex>  the work order's Code 128 content, printed on the
//	              work ticket and scanned on the workshop floor
//	PAY-<24-hex>  the invoice's scan-to-pay code, printed on the
//	              finalised invoice view and print copy
//
// QR image follow-up (documented, not a silent omission): no QR
// library is vendored in this module (go.mod carries only
// golang.org/x/crypto and modernc.org/sqlite, and the stack rule is
// stdlib-first), so the invoice prints the PAY- code string itself
// and the work ticket prints the JOB- code string. Rendering either
// as a scannable QR/Code 128 image needs a vendored encoder — a
// deliberate follow-up decision, not something to smuggle in here.
// The code strings are already the exact payloads those images
// would encode, so nothing about the format changes when they land.
//
// Labour is a measurement, never a price input that moves on its
// own: scans pair up start/stop (1st with 2nd, 3rd with 4th, …),
// each pair's whole minutes sum, and a trailing unpaired scan means
// "still on the floor" and adds nothing yet. Pricing stays
// server-computed from the pricing inputs; measured minutes are
// what a manager compares against the estimate for repeat jobs.
package barcode

import (
	"sort"
	"strings"
	"time"
)

// Kinds returned by ScanCode.
const (
	KindJob = "job"
	KindPay = "pay"
)

// JobCode is the floor-scan code for a work order public id.
func JobCode(publicID string) string { return "JOB-" + publicID }

// PayCode is the scan-to-pay code for an invoice public id.
func PayCode(publicID string) string { return "PAY-" + publicID }

// ScanCode parses a scanned code into its kind ("job" or "pay") and
// the record's public id. The prefix is case-sensitive (it is
// printed uppercase; a lowercase prefix is some other system's
// code), the id must be exactly 24 hex digits, and surrounding
// whitespace — a scanner wedge's trailing Enter — is trimmed. Hex
// case is normalised to lowercase, the stored public_id form.
// Anything else is not ok: garbage in, no guess out.
func ScanCode(code string) (kind string, id string, ok bool) {
	code = strings.TrimSpace(code)
	switch {
	case strings.HasPrefix(code, "JOB-"):
		kind, id = KindJob, code[len("JOB-"):]
	case strings.HasPrefix(code, "PAY-"):
		kind, id = KindPay, code[len("PAY-"):]
	default:
		return "", "", false
	}
	if len(id) != 24 {
		return "", "", false
	}
	for _, c := range id {
		if !isHexDigit(c) {
			return "", "", false
		}
	}
	return kind, strings.ToLower(id), true
}

func isHexDigit(c rune) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

// LabourMinutes measures whole labour minutes from floor-scan
// timestamps: sorted, paired start/stop (1st–2nd, 3rd–4th, …), each
// pair's whole minutes summed. The gap between pairs — a break, or
// another job in between — is not counted, and a trailing unpaired
// scan (work still in progress) adds nothing until its closing scan
// lands. The caller's slice is not mutated.
func LabourMinutes(scans []time.Time) int {
	if len(scans) < 2 {
		return 0
	}
	sorted := make([]time.Time, len(scans))
	copy(sorted, scans)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	minutes := 0
	for i := 0; i+1 < len(sorted); i += 2 {
		minutes += int(sorted[i+1].Sub(sorted[i]) / time.Minute)
	}
	return minutes
}
