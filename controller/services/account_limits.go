package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"

	"livesteam_app/config"
	"livesteam_app/internal/ratelimit"
)

var (
	ErrAccountRateLimited = errors.New("account_rate_limited")
	ErrOTPCooldown = errors.New("otp_resend_cooldown")
	ErrAccountLimiterUnavailable = errors.New("account_limiter_unavailable")
)

const accountRefillRate = 1.0 / 60

// Normalize only the quota identifier, not the stored address or delivery target.
// The account-ID bucket additionally covers equivalent addresses under SQL collation.
func emailQuotaID(email string) (string, error) {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return "", ErrAccountLimiterUnavailable
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("account-rate-limit/email/v1\x00"))
	mac.Write([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func accountQuota(ctx context.Context, scope, id string, capacity int, denied error) error {
	allowed, err := ratelimit.Allow(ctx, config.RedisClient, scope, id, capacity, accountRefillRate)
	if err != nil {
		return ErrAccountLimiterUnavailable
	}
	if !allowed {
		return denied
	}
	return nil
}

func loginEmailQuota(ctx context.Context, email string) error {
	id, err := emailQuotaID(email)
	if err != nil { return err }
	return accountQuota(ctx, "login_email", id, 5, ErrAccountRateLimited)
}

func loginAccountQuota(ctx context.Context, userID string) error {
	return accountQuota(ctx, "login_account", userID, 5, ErrAccountRateLimited)
}

// All OTP issuance paths share one destination cooldown. Consume before
// hashing/updating/sending; never refund after an ambiguous delivery failure.
func otpSendQuota(ctx context.Context, email string) error {
	id, err := emailQuotaID(email)
	if err != nil { return err }
	return accountQuota(ctx, "otp_resend", id, 1, ErrOTPCooldown)
}
