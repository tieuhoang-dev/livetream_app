package services

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"strconv"
	"github.com/redis/go-redis/v9"

	"livesteam_app/config"
	"livesteam_app/internal/ratelimit"
)

var (
	ErrAccountRateLimited = errors.New("account_rate_limited")
	ErrOTPCooldown = errors.New("otp_resend_cooldown")
	ErrOTPQuota = errors.New("otp_issuance_limit")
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
	if err:=accountQuota(ctx,"otp_resend",id,1,ErrOTPCooldown);err!=nil{return err}
	allowed,err:=ratelimit.Allow(ctx,config.RedisClient,"otp_hour",id,5,5.0/3600)
	if err!=nil{return ErrAccountLimiterUnavailable};if !allowed{return ErrOTPQuota}
	return nil
}

// Global provider budget is charged for issuance attempts, including unknown
// destinations and failed sends, to preserve generic responses.
var providerQuotaScript=redis.NewScript(`
local now=redis.call("TIME")
local day=math.floor(tonumber(now[1])/86400)
local key=KEYS[1]
local stored=redis.call("HMGET",key,"day","used")
local count=0
if tonumber(stored[1])==day then count=tonumber(stored[2]) or 0 end
if count>=tonumber(ARGV[1]) then return 0 end
redis.call("HSET",key,"day",day,"used",count+1)
redis.call("EXPIREAT",key,(day+1)*86400)
return 1
`)
func otpProviderQuota(ctx context.Context)error{
	n:=100
	if raw:=strings.TrimSpace(os.Getenv("OTP_PROVIDER_DAILY_BUDGET"));raw!=""{
		value,err:=strconv.Atoi(raw);if err!=nil||value<1||value>100000{return ErrAccountLimiterUnavailable};n=value
	}
	if config.RedisClient==nil{return ErrAccountLimiterUnavailable}
	result,err:=providerQuotaScript.Run(ctx,config.RedisClient,[]string{"otp_provider:daily"},n).Int()
	if err!=nil{return ErrAccountLimiterUnavailable};if result!=1{return ErrOTPQuota};return nil
}
