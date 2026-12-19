package main

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

// generateTotpCode returns the 6-digit RFC 6238 TOTP code for a base32 secret at
// the given time (HMAC-SHA1, 30s period) — matching @pnzj-dev/nowpayments.
func generateTotpCode(secret string, now time.Time) (string, error) {
	key, err := decodeBase32(secret)
	if err != nil {
		return "", err
	}
	counter := uint64(now.Unix() / 30)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)

	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)

	offset := int(sum[len(sum)-1] & 0x0f)
	code := (int(sum[offset])&0x7f)<<24 |
		(int(sum[offset+1])&0xff)<<16 |
		(int(sum[offset+2])&0xff)<<8 |
		(int(sum[offset+3]) & 0xff)
	return fmt.Sprintf("%06d", code%1_000_000), nil
}

// validateTotpCode accepts the current code with ±1 time-step skew tolerance.
func validateTotpCode(secret, code string) bool {
	if code == "" {
		return false
	}
	now := time.Now()
	for _, step := range []int64{-1, 0, 1} {
		want, err := generateTotpCode(secret, now.Add(time.Duration(step)*30*time.Second))
		if err == nil && want == code {
			return true
		}
	}
	return false
}

// decodeBase32 decodes an RFC 4648 base32 secret (tolerates lowercase, spaces,
// hyphens and padding) — same alphabet as the SDK's totp.ts.
func decodeBase32(s string) ([]byte, error) {
	clean := strings.ToUpper(s)
	clean = strings.ReplaceAll(clean, " ", "")
	clean = strings.ReplaceAll(clean, "-", "")
	clean = strings.TrimRight(clean, "=")
	if rem := len(clean) % 8; rem != 0 {
		clean += strings.Repeat("=", 8-rem)
	}
	return base32.StdEncoding.DecodeString(clean)
}
