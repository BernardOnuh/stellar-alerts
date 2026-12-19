package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultToleranceMs = 300000             // 5 minutes
	GracePeriodMs       = 48 * 60 * 60 * 1000 // 48 hours
)

type VerificationResult struct {
	Valid bool
	Error string
}

// Verifier validates HMAC-SHA256 signed webhook deliveries. It supports a
// primary secret plus an optional secondary secret so a webhook signing
// secret can be rotated with zero downtime: during the rotation grace
// period the sender signs with both secrets (comma-separated `v1=`
// signatures), and either one matching is accepted.
type Verifier struct {
	secret          string
	rotationSecret  string
	toleranceMs     int64
	seenNonces      map[string]struct{}
	nonceMutex      sync.RWMutex
}

func NewVerifier(secret string, toleranceMs int64) *Verifier {
	return &Verifier{
		secret:      secret,
		toleranceMs: toleranceMs,
		seenNonces:  make(map[string]struct{}),
	}
}

// SetRotationSecret configures a secondary secret accepted alongside the
// primary during a webhook signing-secret rotation. Pass an empty string to
// clear it once rotation completes.
func (v *Verifier) SetRotationSecret(secret string) {
	v.rotationSecret = secret
}

func (v *Verifier) Verify(payload []byte, signatureHeader string, nonce string) VerificationResult {
	timestamp, signatures, err := v.parseSignatureHeader(signatureHeader)
	if err != nil {
		return VerificationResult{Valid: false, Error: err.Error()}
	}

	currentTime := time.Now().UnixMilli()
	if abs(currentTime-timestamp) > v.toleranceMs {
		return VerificationResult{
			Valid: false,
			Error: fmt.Sprintf("Timestamp drift exceeds tolerance: %dms > %dms", abs(currentTime-timestamp), v.toleranceMs),
		}
	}

	if nonce != "" {
		v.nonceMutex.Lock()
		if _, exists := v.seenNonces[nonce]; exists {
			v.nonceMutex.Unlock()
			return VerificationResult{Valid: false, Error: "Replay attack detected: nonce already used"}
		}
		v.seenNonces[nonce] = struct{}{}
		v.nonceMutex.Unlock()
	}

	secrets := []string{v.secret}
	if v.rotationSecret != "" {
		secrets = append(secrets, v.rotationSecret)
	}

	for _, signature := range signatures {
		for _, secret := range secrets {
			expected := v.sign(secret, payload, timestamp, nonce)
			if hmac.Equal([]byte(signature), []byte(expected)) {
				return VerificationResult{Valid: true}
			}
		}
	}

	return VerificationResult{Valid: false, Error: "Invalid HMAC signature"}
}

// parseSignatureHeader parses a `t=<ms>,v1=<hex>[,v1=<hex>...]` header,
// returning every `v1=` signature present so rotation headers carrying both
// the primary and secondary signature can be checked.
func (v *Verifier) parseSignatureHeader(header string) (int64, []string, error) {
	parts := strings.Split(header, ",")
	var timestamp int64
	var timestampSet bool
	var signatures []string

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "t=") {
			ts, err := strconv.ParseInt(part[2:], 10, 64)
			if err != nil {
				return 0, nil, fmt.Errorf("invalid timestamp")
			}
			timestamp = ts
			timestampSet = true
		} else if strings.HasPrefix(part, "v1=") {
			sig := part[3:]
			if sig != "" {
				signatures = append(signatures, sig)
			}
		}
	}

	if !timestampSet || len(signatures) == 0 {
		return 0, nil, fmt.Errorf("invalid signature header format")
	}

	return timestamp, signatures, nil
}

func (v *Verifier) sign(secret string, payload []byte, timestamp int64, nonce string) string {
	signingPayload := fmt.Sprintf("%d.%s.%s", timestamp, nonce, string(payload))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingPayload))
	return hex.EncodeToString(mac.Sum(nil))
}

func abs(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
