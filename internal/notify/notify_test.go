// Tests for order notifications (Stage 10, Task F3). No test ever
// sends a real WhatsApp message: the WhatsApp sender is exercised
// only against a local httptest gateway, everything else uses the
// recording LogNotifier fake or the disabled no-op.
package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"printflow-go/internal/notify"
)

func TestLogNotifierRecordsArabicReadyMessage(t *testing.T) {
	fake := &notify.LogNotifier{}
	err := fake.Send(context.Background(), "201001234567", notify.TemplateOrderReady, map[string]string{
		"customer_name": "عميل الاختبار", "invoice_number": "42",
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := fake.Snapshot()
	if len(msgs) != 1 {
		t.Fatalf("recorded %d messages, want exactly 1", len(msgs))
	}
	if msgs[0].To != "201001234567" || msgs[0].Template != notify.TemplateOrderReady {
		t.Fatalf("recorded %+v", msgs[0])
	}
	for _, want := range []string{"عميل الاختبار", "42", "جاهز للتسليم"} {
		if !strings.Contains(msgs[0].Text, want) {
			t.Fatalf("message %q missing %q", msgs[0].Text, want)
		}
	}
}

func TestRenderInvoiceTemplatesArabic(t *testing.T) {
	params := map[string]string{"customer_name": "سارة", "invoice_number": "7", "total": "1140.00"}
	issued, err := notify.Render(notify.TemplateInvoiceIssued, params)
	if err != nil || !strings.Contains(issued, "فاتورتك رقم 7") || !strings.Contains(issued, "1140.00") {
		t.Fatalf("issued = %q, %v", issued, err)
	}
	reminder, err := notify.Render(notify.TemplateInvoiceReminder, params)
	if err != nil || !strings.Contains(reminder, "تذكير") || !strings.Contains(reminder, "7") {
		t.Fatalf("reminder = %q, %v", reminder, err)
	}
	quote, err := notify.Render(notify.TemplateQuoteFollowUp, map[string]string{
		"customer_name": "سارة", "quote_number": "3", "total": "500.00",
	})
	if err != nil || !strings.Contains(quote, "عرض السعر رقم 3") {
		t.Fatalf("quote = %q, %v", quote, err)
	}
	if _, err := notify.Render("no_such_template", params); err == nil {
		t.Fatal("unknown template rendered without error")
	}
}

func TestDisabledNotifierIsNoOp(t *testing.T) {
	var n notify.Notifier = notify.DisabledNotifier{}
	if notify.Enabled(n) {
		t.Fatal("disabled notifier reports enabled")
	}
	if err := n.Send(context.Background(), "", notify.TemplateOrderReady, nil); err != nil {
		t.Fatalf("disabled send = %v, want nil no-op", err)
	}
	if notify.Enabled(nil) {
		t.Fatal("nil notifier reports enabled")
	}
}

func TestFromEnvDisabledWhenUnset(t *testing.T) {
	n, err := notify.FromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if notify.Enabled(n) {
		t.Fatal("unset gateway env must disable notifications")
	}
	if err := n.Send(context.Background(), "201001234567", notify.TemplateOrderReady, nil); err != nil {
		t.Fatalf("disabled send = %v, want nil", err)
	}
}

func TestFromEnvRejectsBadGatewayConfig(t *testing.T) {
	env := map[string]string{notify.EnvGatewayURL: "ftp://example.com"}
	if _, err := notify.FromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("non-http gateway URL accepted")
	}
	env = map[string]string{
		notify.EnvGatewayURL: "https://gateway.example",
		notify.EnvUsername:   "user-only",
	}
	if _, err := notify.FromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("username without password accepted")
	}
}

// The WhatsApp sender posts the Gowa gateway shape (POST
// /send/message, JSON {phone, message}, basic auth, X-Device-Id)
// to a LOCAL test server only — never a real gateway.
func TestWhatsAppNotifierPostsToGateway(t *testing.T) {
	var gotPath, gotAuth, gotDevice string
	var gotBody map[string]string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		user, pass, _ := r.BasicAuth()
		gotAuth = user + ":" + pass
		gotDevice = r.Header.Get("X-Device-Id")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":"SUCCESS"}`))
	}))
	defer gateway.Close()

	n := &notify.WhatsAppNotifier{
		BaseURL: gateway.URL + "/", Username: "gw-user", Password: "gw-pass", DeviceID: "main",
	}
	err := n.Send(context.Background(), "+20 100-123-4567", notify.TemplateInvoiceIssued, map[string]string{
		"customer_name": "عميل", "invoice_number": "9", "total": "100.00",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/send/message" || gotAuth != "gw-user:gw-pass" || gotDevice != "main" {
		t.Fatalf("path=%q auth=%q device=%q", gotPath, gotAuth, gotDevice)
	}
	if gotBody["phone"] != "201001234567" {
		t.Fatalf("phone = %q, want normalised digits", gotBody["phone"])
	}
	if !strings.Contains(gotBody["message"], "فاتورتك رقم 9") {
		t.Fatalf("message = %q", gotBody["message"])
	}
}

func TestWhatsAppNotifierGatewayFailureIsError(t *testing.T) {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "device not connected", http.StatusBadGateway)
	}))
	defer gateway.Close()
	n := &notify.WhatsAppNotifier{BaseURL: gateway.URL}
	err := n.Send(context.Background(), "201001234567", notify.TemplateOrderReady, nil)
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v, want gateway 502 error", err)
	}
	if err := n.Send(context.Background(), "not-a-phone", notify.TemplateOrderReady, nil); err == nil {
		t.Fatal("invalid phone accepted")
	}
}

func TestLogNotifierErrorInjection(t *testing.T) {
	boom := errors.New("gateway down")
	fake := &notify.LogNotifier{Err: boom}
	if err := fake.Send(context.Background(), "201001234567", notify.TemplateOrderReady, nil); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want injected failure", err)
	}
}

// NormalizePhone only passes through a genuine WhatsApp user JID
// (digits@s.whatsapp.net); any other @ form is an error, never a
// guess forwarded to the gateway.
func TestNormalizePhoneRestrictsJID(t *testing.T) {
	valid := map[string]string{
		"201001234567@s.whatsapp.net":   "201001234567@s.whatsapp.net",
		" 201001234567@s.whatsapp.net ": "201001234567@s.whatsapp.net",
		"01001234567":                   "201001234567",
		"+20 100-123-4567":              "201001234567",
	}
	for in, want := range valid {
		got, err := notify.NormalizePhone(in)
		if err != nil || got != want {
			t.Errorf("NormalizePhone(%q) = %q, %v; want %q, nil", in, got, err, want)
		}
	}
	invalid := []string{
		"evil@example.com",
		"201001234567@g.us",
		"201001234567@lid",
		"abc@s.whatsapp.net",
		"@s.whatsapp.net",
		"123@s.whatsapp.net",
		"+201001234567@s.whatsapp.net",
		"20100 1234567@s.whatsapp.net",
		"201001234567@s.whatsapp.net.evil.com",
		"201001234567@@s.whatsapp.net",
	}
	for _, in := range invalid {
		if got, err := notify.NormalizePhone(in); err == nil {
			t.Errorf("NormalizePhone(%q) = %q, nil; want error", in, got)
		}
	}
}
