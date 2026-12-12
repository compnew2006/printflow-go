// Tests for barcode/QR scan codes (Stage 10, Task F9): JOB-/PAY-
// parsing and the measured-labour pairing rule.
package barcode_test

import (
	"testing"
	"time"

	"printflow-go/internal/barcode"
)

const testPublicID = "0123456789abcdef01234567"

func TestScanCodeParsesJobAndPay(t *testing.T) {
	kind, id, ok := barcode.ScanCode("JOB-" + testPublicID)
	if !ok || kind != "job" || id != testPublicID {
		t.Fatalf("ScanCode(JOB-…) = %q, %q, %v; want job, %q, true", kind, id, ok, testPublicID)
	}
	kind, id, ok = barcode.ScanCode("PAY-" + testPublicID)
	if !ok || kind != "pay" || id != testPublicID {
		t.Fatalf("ScanCode(PAY-…) = %q, %q, %v; want pay, %q, true", kind, id, ok, testPublicID)
	}
	// A scanner wedge appends Enter/whitespace; surrounding space is
	// trimmed, and hex case is normalised to the stored lowercase id.
	kind, id, ok = barcode.ScanCode("  JOB-0123456789ABCDEF01234567\r\n")
	if !ok || kind != "job" || id != testPublicID {
		t.Fatalf("ScanCode(padded upper) = %q, %q, %v; want job, %q, true", kind, id, ok, testPublicID)
	}
	// The code builders round-trip through the parser.
	if got := barcode.JobCode(testPublicID); got != "JOB-"+testPublicID {
		t.Fatalf("JobCode = %q", got)
	}
	if got := barcode.PayCode(testPublicID); got != "PAY-"+testPublicID {
		t.Fatalf("PayCode = %q", got)
	}
}

func TestScanCodeRejectsGarbage(t *testing.T) {
	for _, code := range []string{
		"",
		"garbage",
		testPublicID,                    // bare id, no prefix
		"JOB-",                          // empty id
		"JOB-0123456789abcdef0123456",   // 23 hex
		"JOB-0123456789abcdef012345678", // 25 hex
		"JOB-0123456789abcdef0123456g",  // non-hex
		"job-" + testPublicID,           // prefix is case-sensitive
		"XXX-" + testPublicID,           // unknown kind
		"JOB_" + testPublicID,           // wrong separator
		"JOB-" + testPublicID + "x",     // trailing junk
		"PAY-" + testPublicID[:12],      // short pay id
	} {
		if kind, id, ok := barcode.ScanCode(code); ok {
			t.Fatalf("ScanCode(%q) = %q, %q, true; want not ok", code, kind, id)
		}
	}
}

func TestLabourMinutesPairsScans(t *testing.T) {
	base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }

	if got := barcode.LabourMinutes(nil); got != 0 {
		t.Fatalf("no scans = %d, want 0", got)
	}
	if got := barcode.LabourMinutes([]time.Time{at(0)}); got != 0 {
		t.Fatalf("one unpaired scan = %d, want 0 (still on the floor)", got)
	}
	// The plan case: two scans 45 minutes apart measure 45 minutes.
	if got := barcode.LabourMinutes([]time.Time{at(0), at(45)}); got != 45 {
		t.Fatalf("two scans 45m apart = %d, want 45", got)
	}
	// Start/stop pairs sum; the gap between pairs (break, other job)
	// is not counted, and a trailing unpaired scan adds nothing yet.
	scans := []time.Time{at(0), at(30), at(90), at(105), at(200)}
	if got := barcode.LabourMinutes(scans); got != 45 {
		t.Fatalf("paired scans = %d, want 30+15=45", got)
	}
	// Input order does not matter; the caller's slice is not mutated.
	shuffled := []time.Time{at(45), at(0)}
	if got := barcode.LabourMinutes(shuffled); got != 45 {
		t.Fatalf("shuffled scans = %d, want 45", got)
	}
	if !shuffled[0].Equal(at(45)) {
		t.Fatal("LabourMinutes mutated the caller's slice")
	}
}
