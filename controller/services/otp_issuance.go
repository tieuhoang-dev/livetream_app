package services

import (
	"context"
	"errors"
	"net/netip"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"livesteam_app/config"
)

var ErrOTPIssuanceLimit = errors.New("otp_issuance_limit")

type otpSourceKey struct{}

// WithOTPSource must receive the trusted-proxy-aware client IP, not an
// arbitrary request header. Non-HTTP callers share a separate internal quota.
func WithOTPSource(ctx context.Context, ip string) context.Context {
	return context.WithValue(ctx, otpSourceKey{}, ip)
}

func otpIPScope(raw string) (string, error) {
	if raw == "" {
		return "internal", nil
	}
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return "", ErrAccountLimiterUnavailable
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String(), nil
	}
	return ip.String(), nil
}

// One Lua transaction for all four rolling windows. Use Redis TIME and a
// unique member per admitted request; no partial charges when a window denies.
var otpIssuanceScript = redis.NewScript(`
local t = redis.call("TIME")
local now = t[1] * 1000 + math.floor(t[2] / 1000)
local windows = {3600000, 86400000, 3600000, 86400000}
local limits = {5, 10, 30, tonumber(ARGV[2])}
for i = 1, #KEYS do
    redis.call("ZREMRANGEBYSCORE", KEYS[i], "-inf", now - windows[i])
    if redis.call("ZCARD", KEYS[i]) >= limits[i] then
        return 0
    end
end
for i = 1, #KEYS do
    redis.call("ZADD", KEYS[i], now, ARGV[1])
    redis.call("PEXPIRE", KEYS[i], windows[i])
end
return 1
`)

func otpIssuanceKeys(namespace, emailID, ipID string) []string {
	// Shared hash tag also keeps the multi-key operation in one Redis Cluster slot.
	p := namespace + ":{otp-issuance}:"
	return []string{p+"email-hour:"+emailID, p+"email-day:"+emailID, p+"ip-hour:"+ipID, p+"global-day"}
}

func reserveIssuance(ctx context.Context, client *redis.Client, keys []string, daily int) error {
	if client == nil || daily < 1 {
		return ErrAccountLimiterUnavailable
	}
	allowed, err := otpIssuanceScript.Run(ctx, client, keys, uuid.NewString(), daily).Int()
	if err != nil || (allowed != 0 && allowed != 1) {
		return ErrAccountLimiterUnavailable
	}
	if allowed == 0 {
		return ErrOTPIssuanceLimit
	}
	return nil
}

func otpIssuanceQuota(ctx context.Context, email string) error {
	emailID, err := emailQuotaID(email)
	if err != nil {
		return err
	}
	raw, _ := ctx.Value(otpSourceKey{}).(string)
	ip, err := otpIPScope(raw)
	if err != nil {
		return err
	}
	ipID, err := emailQuotaID("otp-source:" + ip)
	if err != nil {
		return err
	}
	daily, err := config.OTPGlobalDailyLimit()
	if err != nil {
		return ErrAccountLimiterUnavailable
	}
	// Keep the existing per-destination 60s bucket. Rejected long-window
	// admissions may consume this cooldown but never extend a rolling window.
	if err := otpSendQuota(ctx, email); err != nil {
		return err
	}
	return reserveIssuance(ctx, config.RedisClient, otpIssuanceKeys("auth", emailID, ipID), daily)
}
