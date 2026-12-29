package middleware

import (
	"testing"
	"time"
)

func TestQoeReportToken_SignVerifyAndExpiry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	tok, err := SignQoeReportToken("qoe-secret-32-chars", QoeReportClaims{
		SessionID:   "sess-1",
		ResourceID:  "live:room_1",
		CdnProvider: "aliyun",
		Region:      "cn-east",
		ExpUnix:     now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatalf("SignQoeReportToken: %v", err)
	}
	got, err := VerifyQoeReportToken(tok, "qoe-secret-32-chars", now)
	if err != nil {
		t.Fatalf("VerifyQoeReportToken: %v", err)
	}
	if got.Region != "cn-east" || got.CdnProvider != "aliyun" || got.ResourceID != "live:room_1" {
		t.Fatalf("unexpected claims: %+v", got)
	}
	if _, err := VerifyQoeReportToken(tok, "wrong-secret", now); err == nil {
		t.Fatalf("expected invalid signature error")
	}
	if _, err := VerifyQoeReportToken(tok, "qoe-secret-32-chars", now.Add(6*time.Minute)); err == nil {
		t.Fatalf("expected expiry error")
	}
}
