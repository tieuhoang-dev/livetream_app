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
)

func TestOTPAttemptFormatAndUnavailable(t *testing.T) {
	old := config.RedisClient
	config.RedisClient = nil
	t.Cleanup(func() { config.RedisClient = old })
	expiry := time.Now().Add(time.Minute)
	for _, code := range []string{"12345", "1234567", "12a456", "１２３４５６", "12345 ", ""} {
		if _, err := reserveOTPAttempt(context.Background(), "verify", "user", "hash", code, &expiry); !errors.Is(err, errInvalidOTP) {
			t.Fatalf("malformed code accepted: %q, %v", code, err)
		}
	}
	if _, err := reserveOTPAttempt(context.Background(), "verify", "user", "hash", "012345", &expiry); !errors.Is(err, ErrAccountLimiterUnavailable) {
		t.Fatalf("expected fail closed: %v", err)
	}
	expired := time.Now().Add(-time.Second)
	if _, err := reserveOTPAttempt(context.Background(), "verify", "user", "hash", "012345", &expired); !errors.Is(err, errOTPExpired) {
		t.Fatalf("expected expired OTP: %v", err)
	}
}

func TestOTPAttemptRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR for real OTP attempt counter tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := redis.NewClient(&redis.Options{Addr: addr})
	if err := client.Ping(ctx).Err(); err != nil {
		client.Close()
		t.Fatal(err)
	}
	old := config.RedisClient
	config.RedisClient = client
	user := uuid.NewString()
	hash, nextHash := "salted-hash-one", "salted-hash-two"
	key := otpAttemptKey("verify", user, hash)
	t.Cleanup(func() {
		config.RedisClient = old
		client.Del(context.Background(), key, otpAttemptKey("verify", user, nextHash), otpAttemptKey("reset", user, hash), otpAttemptKey("verify", user, "expired"))
		client.Close()
	})
	expiry := time.Now().Add(2*time.Minute)
	var allowed, denied, failed atomic.Int32
	var seen [3]atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			used, err := reserveOTPAttempt(ctx, "verify", user, hash, "012345", &expiry)
			switch {
			case err == nil:
				if used < 1 || used > 3 {
					failed.Add(1)
					return
				}
				seen[used-1].Add(1)
				allowed.Add(1)
			case errors.Is(err, ErrOTPAttemptsExhausted):
				denied.Add(1)
			default:
				failed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 3 || denied.Load() != 17 || failed.Load() != 0 {
		t.Fatalf("atomic quota: allowed=%d denied=%d failed=%d", allowed.Load(), denied.Load(), failed.Load())
	}
	for i := range seen {
		if seen[i].Load() != 1 {
			t.Fatalf("attempt %d reserved more than once", i+1)
		}
	}
	if used, err := client.Get(ctx, key).Int(); err != nil || used != 3 {
		t.Fatalf("counter must remain at three: %d %v", used, err)
	}
	ttl, err := client.PTTL(ctx, key).Result()
	if err != nil || ttl <= 0 || ttl > time.Until(expiry)+time.Second {
		t.Fatalf("counter TTL not bounded by OTP expiry: %v %v", ttl, err)
	}
	time.Sleep(50*time.Millisecond)
	if _, err := reserveOTPAttempt(ctx, "verify", user, hash, "012345", &expiry); !errors.Is(err, ErrOTPAttemptsExhausted) {
		t.Fatal("attempts unexpectedly refilled")
	}
	laterTTL, err := client.PTTL(ctx, key).Result()
	if err != nil || laterTTL >= ttl {
		t.Fatalf("denied request extended TTL: before=%v after=%v", ttl, laterTTL)
	}
	for _, challenge := range []struct{ purpose, hash string }{{"verify", nextHash}, {"reset", hash}} {
		if used, err := reserveOTPAttempt(ctx, challenge.purpose, user, challenge.hash, "012345", &expiry); err != nil || used != 1 {
			t.Fatalf("independent challenge rejected: %d %v", used, err)
		}
	}
	expired := time.Now().Add(-time.Second)
	if _, err := reserveOTPAttempt(ctx, "verify", user, "expired", "012345", &expired); !errors.Is(err, errOTPExpired) {
		t.Fatalf("expired challenge: %v", err)
	}
	if n, err := client.Exists(ctx, otpAttemptKey("verify", user, "expired")).Result(); err != nil || n != 0 {
		t.Fatal("expired challenge must not create counter")
	}
}
