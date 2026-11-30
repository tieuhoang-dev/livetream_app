package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	"livesteam_app/config"
)

const maxOTPAttempts = 3

var (
	ErrOTPAttemptsExhausted = errors.New("otp_attempts_exhausted")
	errInvalidOTP = errors.New("invalid_otp")
	errOTPExpired = errors.New("otp_expired")
)

// Reserve one attempt atomically before bcrypt. The absolute deadline never
// moves on retries; there is no refill. Only the first three calls are admitted.
var otpAttemptScript = redis.NewScript(`
local expires = tonumber(ARGV[1])
local max = tonumber(ARGV[2])
local now = redis.call("TIME")
local millis = now[1] * 1000 + math.floor(now[2] / 1000)
if expires <= millis then
    return -1
end
local used = tonumber(redis.call("GET", KEYS[1]) or "0")
if used >= max then
    return 0
end
used = redis.call("INCR", KEYS[1])
redis.call("PEXPIREAT", KEYS[1], expires)
return used
`)

func validOTPCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := range code {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// A freshly salted bcrypt hash is unique to each issued OTP, even when the
// random six-digit value repeats. Never expose the hash itself in Redis keys.
func otpAttemptKey(purpose, userID, otpHash string) string {
	digest := sha256.Sum256([]byte(otpHash))
	return "otp_attempt:" + purpose + ":" + userID + ":" + hex.EncodeToString(digest[:])
}

func reserveOTPAttempt(ctx context.Context, purpose, userID, otpHash, code string, expires *time.Time) (int, error) {
	if expires == nil || otpHash == "" || !time.Now().Before(*expires) {
		return 0, errOTPExpired
	}
	if !validOTPCode(code) {
		return 0, errInvalidOTP
	}
	if config.RedisClient == nil {
		return 0, ErrAccountLimiterUnavailable
	}
	used, err := otpAttemptScript.Run(ctx, config.RedisClient,
		[]string{otpAttemptKey(purpose, userID, otpHash)}, expires.UnixMilli(), maxOTPAttempts).Int()
	if err != nil {
		return 0, ErrAccountLimiterUnavailable
	}
	switch {
	case used == -1:
		return 0, errOTPExpired
	case used == 0:
		return 0, ErrOTPAttemptsExhausted
	case used >= 1 && used <= maxOTPAttempts:
		return used, nil
	default:
		return 0, ErrAccountLimiterUnavailable
	}
}
