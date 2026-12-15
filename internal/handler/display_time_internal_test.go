package handler

import (
	"testing"
	"time"
)

// Stored timestamps are UTC (strftime ...Z); display must convert to
// the server-local timezone. Africa/Cairo is UTC+2 in December, so
// 22:30 UTC is 00:30 the next day locally — the date must roll too.
func TestFormatInvoiceDateUsesLocalTimezone(t *testing.T) {
	cairo, err := time.LoadLocation("Africa/Cairo")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	old := time.Local
	time.Local = cairo
	defer func() { time.Local = old }()

	if got := formatInvoiceDate("2026-12-15T22:30:00.000Z"); got != "2026-12-16 00:30" {
		t.Fatalf("formatInvoiceDate = %q, want %q (Africa/Cairo)", got, "2026-12-16 00:30")
	}
	if got := formatInvoiceDate("2026-12-15T10:00:00.000Z"); got != "2026-12-15 12:00" {
		t.Fatalf("formatInvoiceDate = %q, want %q (Africa/Cairo)", got, "2026-12-15 12:00")
	}
	// Unparseable / date-only values pass through unchanged.
	if got := formatInvoiceDate("2026-12-15"); got != "2026-12-15" {
		t.Fatalf("date-only = %q, want unchanged", got)
	}
	if got := formatInvoiceDate(""); got != "" {
		t.Fatalf("empty = %q, want empty", got)
	}
}
