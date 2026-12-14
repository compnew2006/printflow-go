package notify_test

import (
	"strings"
	"testing"

	"printflow-go/internal/notify"
)

func TestRenderCustomPlaceholdersAndMissing(t *testing.T) {
	got := notify.RenderCustom("يا {customer_name} فاتورتك {invoice_number} مستحقة {total}",
		map[string]string{"customer_name": "أحمد", "invoice_number": "INV-7", "total": "100.00"})
	if got != "يا أحمد فاتورتك INV-7 مستحقة 100.00" {
		t.Fatalf("RenderCustom = %q", got)
	}
	// Missing name greets generically; missing number leaves no raw
	// placeholder or dangling "رقم )".
	got = notify.RenderCustom("أهلًا {customer_name}، طلبك (فاتورة رقم {invoice_number}) جاهز", nil)
	if strings.Contains(got, "{") || strings.Contains(got, "رقم )") || !strings.Contains(got, "عميلنا العزيز") {
		t.Fatalf("RenderCustom missing params = %q", got)
	}
}
