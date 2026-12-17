package commonv1

import (
	"net/http"
	"testing"

	kratoserrors "github.com/go-kratos/kratos/v2/errors"
)

func TestErrorReasonHTTPStatusMapping(t *testing.T) {
	err := ErrorErrorReasonInsufficientBalance("balance too low")
	ke := kratoserrors.FromError(err)
	if ke == nil || ke.Code != http.StatusPaymentRequired {
		t.Fatalf("expected HTTP 402, got %+v", ke)
	}
	if !IsErrorReasonInsufficientBalance(err) {
		t.Fatalf("IsErrorReasonInsufficientBalance returned false")
	}

	cdnErr := ErrorErrorReasonCdnUnavailable("all cdn providers degraded")
	if ke := kratoserrors.FromError(cdnErr); ke == nil || ke.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503, got %+v", ke)
	}
}
