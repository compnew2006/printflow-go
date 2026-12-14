package handler

import (
	"errors"
	"fmt"
	"testing"

	"printflow-go/internal/store"
	"printflow-go/internal/tenant"
)

// TestUserErrorClassificationIsTyped: the 422-vs-500 classifiers key
// on the typed store.ErrValidation sentinel, never on the Arabic
// message text. A wrapped validation error whose wording shares
// nothing with the old substrings still classifies as a user error,
// and an untyped error that happens to contain an old substring
// does not — so rewording a message can never reclassify a refusal.
func TestUserErrorClassificationIsTyped(t *testing.T) {
	classifiers := map[string]func(error) bool{
		"costs":      isArabicUserError,
		"counters":   isCounterUserError,
		"employees":  isEmployeeUserError,
		"quotations": isQuotationUserError,
	}
	typed := fmt.Errorf("outer wrap: %w", &store.ValidationError{Msg: "reworded refusal, no legacy fragments"})
	untyped := errors.New("اسم العميل مطلوب — تاريخ بالسالب مش موجود غير معروف اختار مربوط وقت الشغل دقايق السماح صلاحية العرض الماكينة دي مش موجودة ما بيرجعش لورا")
	for name, classify := range classifiers {
		if !classify(typed) {
			t.Errorf("%s: wrapped ErrValidation with reworded text not classified as user error", name)
		}
		if classify(untyped) {
			t.Errorf("%s: untyped error containing legacy substrings classified as user error", name)
		}
	}
}

// TestProvisionErrorMessageIsTyped: the super-admin tenant message
// mapping keys on typed tenant sentinels, not on Provision's English
// message text — an untyped error carrying the old substrings falls
// through to the generic message.
func TestProvisionErrorMessageIsTyped(t *testing.T) {
	for _, msg := range []string{
		`tenant slug "fajr" already exists`,
		`invalid tenant slug "Bad Slug": must match ^[a-z0-9-]{2,32}$ and not be 'system'`,
	} {
		if got := provisionErrorMessage(errors.New(msg)); got != "حاول تاني" {
			t.Errorf("provisionErrorMessage(untyped %q) = %q, want generic", msg, got)
		}
	}
	// Wrapped sentinels with reworded text still map to their
	// specific Arabic message.
	if got := provisionErrorMessage(fmt.Errorf("reworded: %w", tenant.ErrTenantSlugExists)); got != "المعرّف ده مستخدَم قبل كده — اختار معرّف تاني" {
		t.Errorf("provisionErrorMessage(ErrTenantSlugExists) = %q", got)
	}
	if got := provisionErrorMessage(fmt.Errorf("reworded: %w", tenant.ErrInvalidTenantSlug)); got != "معرّف المطبعة لازم يكون حروف إنجليزية صغيرة وأرقام و`-` بس، من حرفين لـ 32 حرف، ومش system" {
		t.Errorf("provisionErrorMessage(ErrInvalidTenantSlug) = %q", got)
	}
}
