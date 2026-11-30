package services

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
)

func TestAccountEmailQuotaID(t *testing.T) {
	t.Setenv("JWT_SECRET", "account-quota-test-key")
	a, err := emailQuotaID(" Alice@Example.COM ")
	if err != nil { t.Fatal(err) }
	b, err := emailQuotaID("alice@example.com")
	if err != nil || a != b || len(a) != 64 {
		t.Fatal("email identifiers must be normalized and hashed")
	}
	c, err := emailQuotaID("bob@example.com")
	if err != nil || a == c { t.Fatal("distinct email identifiers collided") }
	t.Setenv("JWT_SECRET", "")
	if _, err := emailQuotaID("alice@example.com"); !errors.Is(err, ErrAccountLimiterUnavailable) {
		t.Fatal("missing secret must fail closed")
	}
}

func TestLoginQuotaBeforeDatabase(t *testing.T) {
	t.Setenv("JWT_SECRET", "account-quota-test-key")
	oldDB, oldRedis := config.DB, config.RedisClient
	config.DB = nil
	client := testsupport.RateLimitRedis(func(string) int64 { return 0 })
	config.RedisClient = client
	t.Cleanup(func() {
		config.DB, config.RedisClient = oldDB, oldRedis
		client.Close()
	})
	if _, err := LoginContext(context.Background(), "alice@example.com", "wrong"); !errors.Is(err, ErrAccountRateLimited) {
		t.Fatalf("expected quota rejection before database: %v", err)
	}
	config.RedisClient = nil
	if _, err := LoginContext(context.Background(), "alice@example.com", "wrong"); !errors.Is(err, ErrAccountLimiterUnavailable) {
		t.Fatalf("expected fail closed before database: %v", err)
	}
}

func TestAccountQuotaRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" { t.Skip("set TEST_REDIS_ADDR for real account quota tests") }
	t.Setenv("JWT_SECRET", "account-quota-test-key")
	ctx := context.Background()
	client := redis.NewClient(&redis.Options{Addr: addr})
	if err := client.Ping(ctx).Err(); err != nil { client.Close(); t.Fatal(err) }
	old := config.RedisClient
	config.RedisClient = client
	email := uuid.NewString()+"@example.invalid"
	emailID, err := emailQuotaID(email)
	if err != nil { t.Fatal(err) }
	userID := uuid.NewString()
	t.Cleanup(func() {
		config.RedisClient = old
		client.Del(ctx, "rate_limit:otp_resend:"+emailID, "rate_limit:otp_hour:"+emailID, "rate_limit:login_email:"+emailID, "rate_limit:login_account:"+userID)
		client.Close()
	})
	for i := 0; i < 5; i++ {
		if err := loginEmailQuota(ctx, email); err != nil { t.Fatal(err) }
		if err := loginAccountQuota(ctx, userID); err != nil { t.Fatal(err) }
	}
	if !errors.Is(loginEmailQuota(ctx, email), ErrAccountRateLimited) ||
		!errors.Is(loginAccountQuota(ctx, userID), ErrAccountRateLimited) {
		t.Fatal("sixth login attempt must be denied")
	}
	var allowed, denied, failed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch err := otpSendQuota(ctx, email); {
			case err == nil: allowed.Add(1)
			case errors.Is(err, ErrOTPCooldown): denied.Add(1)
			default: failed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 1 || denied.Load() != 11 || failed.Load() != 0 {
		t.Fatalf("concurrent OTP quota: allowed=%d denied=%d failed=%d", allowed.Load(), denied.Load(), failed.Load())
	}
}

func TestOTPProviderDailyBudget(t *testing.T){
	addr:=os.Getenv("TEST_REDIS_ADDR");if addr==""{t.Skip("set TEST_REDIS_ADDR")}
	ctx:=context.Background();client:=redis.NewClient(&redis.Options{Addr:addr});defer client.Close()
	key:="otp_provider:test:"+uuid.NewString();defer client.Del(ctx,key)
	var ok,denied,failed atomic.Int32
	var wg sync.WaitGroup
	for i:=0;i<12;i++{wg.Add(1);go func(){defer wg.Done();v,e:=providerQuotaScript.Run(ctx,client,[]string{key},3).Int();switch{case e!=nil:failed.Add(1);case v==1:ok.Add(1);case v==0:denied.Add(1);default:failed.Add(1)}}()}
	wg.Wait()
	if ok.Load()!=3||denied.Load()!=9||failed.Load()!=0{t.Fatalf("budget %d %d %d",ok.Load(),denied.Load(),failed.Load())}
	if ttl,err:=client.TTL(ctx,key).Result();err!=nil||ttl<=0||ttl>24*time.Hour{t.Fatalf("invalid TTL %v %v",ttl,err)}
}
