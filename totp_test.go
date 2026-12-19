package main

import (
	"testing"
	"time"
)

// RFC 6238 Appendix B test vector (SHA1, 8-digit "94287082" at T=59) — the
// 6-digit equivalent is "287082".
func TestGenerateTotpCodeRFCVector(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // base32("12345678901234567890")
	code, err := generateTotpCode(secret, time.Unix(59, 0))
	if err != nil {
		t.Fatalf("generateTotpCode: %v", err)
	}
	if code != "287082" {
		t.Fatalf("expected 287082, got %s", code)
	}
}

func TestValidateTotpCodeRoundTrip(t *testing.T) {
	const secret = "JBSWY3DPEHPK3PXP"
	code, err := generateTotpCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generateTotpCode: %v", err)
	}
	if !validateTotpCode(secret, code) {
		t.Fatalf("validateTotpCode rejected a freshly generated code %q", code)
	}
	if validateTotpCode("DIFFERENTSECRET", code) {
		t.Fatalf("validateTotpCode accepted a code from a different secret")
	}
	if validateTotpCode(secret, "") {
		t.Fatalf("validateTotpCode accepted an empty code")
	}
}

func TestDecodeBase32ToleratesFormatting(t *testing.T) {
	a, err := decodeBase32("JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatalf("decodeBase32: %v", err)
	}
	b, err := decodeBase32("jbswy3dpehpk3pxp")
	if err != nil {
		t.Fatalf("decodeBase32 lowercase: %v", err)
	}
	if string(a) != string(b) {
		t.Fatalf("decodeBase32 should be case-insensitive")
	}
}
