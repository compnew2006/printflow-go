// Package notify sends customer notifications (Stage 10, Task F3):
// order-ready and invoice-issued messages, plus follow-up reminders,
// over WhatsApp through the owner's existing Gowa gateway.
//
// Rules (design doc F3 + plan Task F3):
//   - No new provider and no credentials in code: the gateway URL and
//     its basic-auth credentials come from the environment only
//     (FromEnv). Unset gateway URL = notifications disabled, a
//     no-op — the shop runs exactly as before.
//   - A send failure is the caller's to log; it never blocks the
//     stage transition or invoice issue that triggered it (the
//     handlers commit first, notify after, and only log failures).
//   - Tests never send a real message: LogNotifier records instead
//     of sending, and the WhatsApp sender is only ever pointed at a
//     local test gateway in tests.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Template codes. Stable identifiers, not display text — Render maps
// each to its Arabic message.
const (
	TemplateOrderReady      = "order_ready"
	TemplateInvoiceIssued   = "invoice_issued"
	TemplateInvoiceReminder = "invoice_reminder"
	TemplateQuoteFollowUp   = "quote_followup"
)

// Environment variables for the owner's existing Gowa gateway. The
// password is read from the environment only and is never logged.
const (
	EnvGatewayURL = "PRINTFLOW_WHATSAPP_GATEWAY_URL"
	EnvUsername   = "PRINTFLOW_WHATSAPP_USERNAME"
	EnvPassword   = "PRINTFLOW_WHATSAPP_PASSWORD"
	EnvDeviceID   = "PRINTFLOW_WHATSAPP_DEVICE_ID"
)

// Notifier sends one templated message to a customer phone number.
// params carries the template's values (customer_name,
// invoice_number, quote_number, total — total pre-formatted EGP).
type Notifier interface {
	Send(ctx context.Context, to, template string, params map[string]string) error
}

// Enabled reports whether n will actually deliver: nil and the
// disabled no-op report false, every real sender true.
func Enabled(n Notifier) bool {
	if n == nil {
		return false
	}
	if e, ok := n.(interface{ Enabled() bool }); ok {
		return e.Enabled()
	}
	return true
}

// DisabledNotifier is the no-op used when no gateway is configured:
// Send always succeeds without delivering anything, so callers need
// no special case — but Enabled is false, so a manual chase can
// refuse to mark an invoice chased when nothing was sent.
type DisabledNotifier struct{}

func (DisabledNotifier) Enabled() bool { return false }
func (DisabledNotifier) Send(context.Context, string, string, map[string]string) error {
	return nil
}

// Message is one recorded send (LogNotifier).
type Message struct {
	To       string
	Template string
	Params   map[string]string
	Text     string
}

// LogNotifier records messages instead of sending them — the fake
// every test uses. Err, when set, is returned after recording, to
// exercise the failure path.
type LogNotifier struct {
	mu       sync.Mutex
	Messages []Message
	Err      error
}

func (l *LogNotifier) Send(_ context.Context, to, template string, params map[string]string) error {
	text, err := Render(template, params)
	if err != nil {
		return err
	}
	return l.record(to, template, params, text)
}

// SendText records a pre-rendered message (settings-center custom
// template body) under its template code.
func (l *LogNotifier) SendText(_ context.Context, to, template, text string) error {
	return l.record(to, template, nil, text)
}

func (l *LogNotifier) record(to, template string, params map[string]string, text string) error {
	if strings.TrimSpace(to) == "" {
		return errors.New("notify: recipient phone is required")
	}
	copied := make(map[string]string, len(params))
	for k, v := range params {
		copied[k] = v
	}
	l.mu.Lock()
	l.Messages = append(l.Messages, Message{To: to, Template: template, Params: copied, Text: text})
	l.mu.Unlock()
	return l.Err
}

// Snapshot returns a copy of the recorded messages.
func (l *LogNotifier) Snapshot() []Message {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Message(nil), l.Messages...)
}

// Render builds the Arabic message text for a template. Missing
// params degrade gracefully (no dangling "رقم " with nothing after
// it); an unknown template is an error, never a silent blank send.
func Render(template string, params map[string]string) (string, error) {
	name := strings.TrimSpace(params["customer_name"])
	if name == "" {
		name = "عميلنا العزيز"
	}
	switch template {
	case TemplateOrderReady:
		msg := fmt.Sprintf("أهلًا %s، طلبك بقى جاهز للتسليم", name)
		if n := params["invoice_number"]; n != "" {
			msg = fmt.Sprintf("أهلًا %s، طلبك (فاتورة رقم %s) بقى جاهز للتسليم", name, n)
		}
		return msg + ". تقدر تستلمه من المطبعة في أي وقت يناسبك. شكرًا لثقتك فينا.", nil
	case TemplateInvoiceIssued:
		msg := fmt.Sprintf("أهلًا %s، صدرت فاتورتك", name)
		if n := params["invoice_number"]; n != "" {
			msg += " رقم " + n
		}
		if total := params["total"]; total != "" {
			msg += fmt.Sprintf(" بإجمالي %s جنيه", total)
		}
		return msg + ". شكرًا لتعاملك معانا.", nil
	case TemplateInvoiceReminder:
		msg := fmt.Sprintf("أهلًا %s، ده تذكير ودي بفاتورتك", name)
		if n := params["invoice_number"]; n != "" {
			msg += " رقم " + n
		}
		if total := params["total"]; total != "" {
			msg += fmt.Sprintf(" بإجمالي %s جنيه", total)
		}
		return msg + " اللي لسه مستحقة. لو دفعتها خلاص، تجاهل الرسالة دي. شكرًا ليك.", nil
	case TemplateQuoteFollowUp:
		msg := fmt.Sprintf("أهلًا %s، بنتابع معاك عرض السعر", name)
		if n := params["quote_number"]; n != "" {
			msg += " رقم " + n
		}
		if total := params["total"]; total != "" {
			msg += fmt.Sprintf(" بإجمالي %s جنيه", total)
		}
		return msg + ". لو حابب نبدأ الشغل أو عندك أي استفسار، رد علينا هنا.", nil
	default:
		return "", fmt.Errorf("notify: unknown template %q", template)
	}
}

// RenderCustom fills a shop-edited template body (settings center,
// migration 053): {customer_name} {invoice_number} {quote_number}
// {total}. A missing customer name degrades to the same greeting
// Render uses; other missing values render empty rather than leaving
// a raw placeholder in a customer message.
func RenderCustom(body string, params map[string]string) string {
	name := strings.TrimSpace(params["customer_name"])
	if name == "" {
		name = "عميلنا العزيز"
	}
	text := strings.NewReplacer(
		"{customer_name}", name,
		"{invoice_number}", params["invoice_number"],
		"{quote_number}", params["quote_number"],
		"{total}", params["total"],
	).Replace(body)
	// Missing values must not leave dangling fragments from the
	// seeded bodies ("(فاتورة رقم )", "بإجمالي  جنيه").
	text = strings.ReplaceAll(text, " (فاتورة رقم )", "")
	text = strings.ReplaceAll(text, " بإجمالي  جنيه", "")
	text = strings.ReplaceAll(text, " رقم  ", " ")
	return text
}

// NormalizePhone turns a stored customer phone into the digits-only
// international form the gateway expects: spaces/dashes/parentheses
// and a leading + are stripped, and an Egyptian local mobile
// (01xxxxxxxxx, the form customers are usually recorded in) gains
// the 20 country code. A full WhatsApp user JID passes through
// only in the exact digits@s.whatsapp.net form; any other @ form
// (another domain, a group JID, a non-digit user part) is an error
// rather than a guess forwarded to the gateway.
func NormalizePhone(phone string) (string, error) {
	p := strings.TrimSpace(phone)
	if strings.Contains(p, "@") {
		digits, ok := strings.CutSuffix(p, "@s.whatsapp.net")
		if !ok || len(digits) < 7 || len(digits) > 15 || !isDigits(digits) {
			return "", fmt.Errorf("notify: invalid phone %q", phone)
		}
		return p, nil
	}
	p = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(p)
	p = strings.TrimPrefix(p, "+")
	if !isDigits(p) {
		return "", fmt.Errorf("notify: invalid phone %q", phone)
	}
	if len(p) == 11 && strings.HasPrefix(p, "01") {
		p = "20" + p[1:]
	}
	if len(p) < 7 || len(p) > 15 {
		return "", fmt.Errorf("notify: invalid phone %q", phone)
	}
	return p, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// WhatsAppNotifier sends through the owner's existing Gowa gateway:
// POST {BaseURL}/send/message with JSON {phone, message}, basic
// auth when credentials are set, and X-Device-Id when a device is
// named. BaseURL/credentials come from the environment (FromEnv) —
// never from code or the database.
type WhatsAppNotifier struct {
	BaseURL  string
	Username string
	Password string
	DeviceID string
	// Client is injectable for tests (local gateway only); nil means
	// a default client with a bounded timeout so a hung gateway can
	// never stall a stage transition for long.
	Client *http.Client
}

func (w *WhatsAppNotifier) Enabled() bool { return strings.TrimSpace(w.BaseURL) != "" }

func (w *WhatsAppNotifier) Send(ctx context.Context, to, template string, params map[string]string) error {
	text, err := Render(template, params)
	if err != nil {
		return err
	}
	return w.SendText(ctx, to, template, text)
}

// SendText sends pre-rendered text (settings-center custom template
// body) through the same gateway path as Send.
func (w *WhatsAppNotifier) SendText(ctx context.Context, to, template, text string) error {
	if !w.Enabled() {
		return errors.New("notify: whatsapp gateway URL is not configured")
	}
	phone, err := NormalizePhone(to)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"phone": phone, "message": text})
	if err != nil {
		return fmt.Errorf("notify: encode gateway request: %w", err)
	}
	endpoint := strings.TrimRight(strings.TrimSpace(w.BaseURL), "/") + "/send/message"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("notify: build gateway request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if w.Username != "" {
		req.SetBasicAuth(w.Username, w.Password)
	}
	if w.DeviceID != "" {
		req.Header.Set("X-Device-Id", w.DeviceID)
	}
	client := w.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("notify: whatsapp gateway: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("notify: whatsapp gateway returned %d: %s",
			resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

// FromEnv builds the notifier from the environment: no gateway URL
// means DisabledNotifier (the default — notifications off, shop
// unaffected). A configured but malformed URL, or half a credential
// pair, is a startup error so the misconfiguration is fixed rather
// than silently dropping customer messages.
func FromEnv(getenv func(string) string) (Notifier, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	base := strings.TrimSpace(getenv(EnvGatewayURL))
	if base == "" {
		return DisabledNotifier{}, nil
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("%s must be an http(s) URL", EnvGatewayURL)
	}
	username := getenv(EnvUsername)
	password := getenv(EnvPassword)
	if (username == "") != (password == "") {
		return nil, fmt.Errorf("%s and %s must be set together", EnvUsername, EnvPassword)
	}
	return &WhatsAppNotifier{
		BaseURL:  base,
		Username: username,
		Password: password,
		DeviceID: strings.TrimSpace(getenv(EnvDeviceID)),
	}, nil
}
