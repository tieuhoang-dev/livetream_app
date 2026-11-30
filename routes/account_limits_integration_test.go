package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"livesteam_app/config"
	"livesteam_app/models"
	"livesteam_app/routes"
)

func TestAccountLimitsHTTPIntegration(t *testing.T) {
	dsn, addr := os.Getenv("TEST_MYSQL_DSN"), os.Getenv("TEST_REDIS_ADDR")
	if dsn == "" || addr == "" {
		t.Skip("set TEST_MYSQL_DSN and TEST_REDIS_ADDR for account quota integration")
	}
	t.Setenv("JWT_SECRET", "account-route-test-secret")
	t.Setenv("BREVO_API_KEY", "")
	t.Setenv("FROM_EMAIL", "")
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{DisableForeignKeyConstraintWhenMigrating: true, Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	t.Cleanup(func() { sqlDB.Close() })
	if err := models.MigrateAll(db); err != nil { t.Fatal(err) }
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { rdb.Close() })
	if err := rdb.Ping(context.Background()).Err(); err != nil { t.Fatal(err) }
	oldDB, oldRedis, oldHub := config.DB, config.RedisClient, config.Realtime
	config.DB, config.RedisClient = db, rdb
	t.Cleanup(func() {
		if config.Realtime != nil && config.Realtime != oldHub { config.Realtime.Close() }
		config.DB, config.RedisClient, config.Realtime = oldDB, oldRedis, oldHub
	})
	const password = "local-account-test-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil { t.Fatal(err) }
	fixture := func(verified bool) models.User {
		t.Helper()
		id := uuid.NewString()
		status := "pending"
		if verified { status = "active" }
		user := models.User{ID:id, Username:id, Email:id+"@example.invalid", PasswordHash:string(hash), Role:"user", IsVerified:verified, Status:status}
		if err := db.Create(&user).Error; err != nil { t.Fatal(err) }
		t.Cleanup(func(){ db.Where("id = ?", id).Delete(&models.User{}) })
		return user
	}
	active, other, pending := fixture(true), fixture(true), fixture(false)
	router := gin.New()
	if err := router.SetTrustedProxies(nil); err != nil { t.Fatal(err) }
	routes.Setup(router)
	// Unique source IP per request avoids exercising the existing IP bucket.
	// All account quotas below are still enforced by real Redis.
	// Reserve a fresh random IPv6 prefix rather than sharing IP keys across runs.
	prefix := uuid.New()
	ipPrefix := fmt.Sprintf("2001:db8:%x:%x:%x:%x", prefix[0:2], prefix[2:4], prefix[4:6], prefix[6:8])
	seq := 0
	call := func(path string, data gin.H, want int) {
		t.Helper()
		seq++
		raw, err := json.Marshal(data)
		if err != nil { t.Fatal(err) }
		req := httptest.NewRequest("POST", path, bytes.NewReader(raw))
		req.RemoteAddr = fmt.Sprintf("[%s::%x]:12345", ipPrefix, seq)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s got %d want %d: %s", path, rec.Code, want, rec.Body.String())
		}
		if want == 429 && path != "/api/users/verify" && path != "/api/users/password/reset" && rec.Header().Get("Retry-After") != "60" {
			t.Fatal("missing account retry hint")
		}
		if want == 429 && (path == "/api/users/verify" || path == "/api/users/password/reset") {
			if !strings.Contains(rec.Body.String(), "otp_attempts_exhausted") || rec.Header().Get("Retry-After") != "" {
				t.Fatalf("expected permanent challenge exhaustion, got %s", rec.Body.String())
			}
		}
	}
	read := func(id string) models.User {
		t.Helper()
		var u models.User
		if err := db.First(&u, "id = ?", id).Error; err != nil { t.Fatal(err) }
		return u
	}
	for i := 0; i < 5; i++ {
		call("/api/users/login", gin.H{"email":active.Email, "password":"wrong"}, 400)
	}
	call("/api/users/login", gin.H{"email":strings.ToUpper(active.Email), "password":password}, 429)
	call("/api/users/login", gin.H{"email":other.Email, "password":password}, 200)
	// No real mail credentials: accepted issuance writes an OTP, then returns 502.
	call("/api/users/password/reset-request", gin.H{"email":active.Email}, 502)
	before := read(active.ID)
	if before.PasswordResetCodeHash == "" || before.PasswordResetExpiresAt == nil || !before.PasswordResetExpiresAt.After(time.Now()) {
		t.Fatal("first reset did not issue OTP")
	}
	call("/api/users/password/reset-request", gin.H{"email":active.Email}, 429)
	after := read(active.ID)
	if after.PasswordResetCodeHash != before.PasswordResetCodeHash || !after.PasswordResetExpiresAt.Equal(*before.PasswordResetExpiresAt) {
		t.Fatal("rejected reset mutated OTP")
	}
	call("/api/users/verify/resend", gin.H{"email":pending.Email}, 502)
	before = read(pending.ID)
	if before.VerificationCodeHash == "" || before.VerificationExpiresAt == nil {
		t.Fatal("resend did not issue verification OTP")
	}
	call("/api/users/verify/resend", gin.H{"email":pending.Email}, 429)
	after = read(pending.ID)
	if after.VerificationCodeHash != before.VerificationCodeHash || !after.VerificationExpiresAt.Equal(*before.VerificationExpiresAt) {
		t.Fatal("rejected resend mutated OTP")
	}
	call("/api/users/verify/resend", gin.H{"email":other.Email}, 400)

	// Install known test OTPs directly, never send external email. The freshly
	// salted hashes represent separate challenges just like actual issuance.
	seedOTP := func(user models.User, purpose string, code string) {
		t.Helper()
		hash, err := bcrypt.GenerateFromPassword([]byte(code), bcrypt.MinCost)
		if err != nil { t.Fatal(err) }
		column := "verification"
		if purpose == "reset" { column = "password_reset" }
		hashColumn := column+"_code_hash"
		expiryColumn := column+"_expires_at"
		if err := db.Model(&models.User{}).Where("id = ?", user.ID).Updates(map[string]interface{}{
			hashColumn: string(hash), expiryColumn: time.Now().Add(time.Minute),
		}).Error; err != nil { t.Fatal(err) }
	}

	t.Run("verification three attempts and replacement challenge", func(t *testing.T) {
		seedOTP(pending, "verify", "123456")
		call("/api/users/verify", gin.H{"email":pending.Email, "code":"12345"}, 400)
		for i := 0; i < 3; i++ {
			want := 400
			if i == 2 { want = 429 }
			call("/api/users/verify", gin.H{"email":pending.Email, "code":"000000"}, want)
		}
		call("/api/users/verify", gin.H{"email":pending.Email, "code":"123456"}, 429)
		if read(pending.ID).IsVerified { t.Fatal("exhausted OTP verified user") }
		seedOTP(pending, "verify", "123456")
		// A fresh challenge with the same six digits gets its own three attempts.
		call("/api/users/verify", gin.H{"email":pending.Email, "code":"000000"}, 400)
		call("/api/users/verify", gin.H{"email":pending.Email, "code":"000000"}, 400)
		call("/api/users/verify", gin.H{"email":pending.Email, "code":"123456"}, 200)
		if !read(pending.ID).IsVerified { t.Fatal("valid third attempt did not verify") }
		call("/api/users/verify", gin.H{"email":pending.Email, "code":"123456"}, 400)
	})

	t.Run("reset three attempts and replacement challenge", func(t *testing.T) {
		seedOTP(active, "reset", "654321")
		original := read(active.ID).PasswordHash
		payload := func(code string) gin.H {
			return gin.H{"email":active.Email, "code":code, "new_password":"new-local-otp-test-password"}
		}
		for i := 0; i < 3; i++ {
			want := 400
			if i == 2 { want = 429 }
			call("/api/users/password/reset", payload("000000"), want)
		}
		call("/api/users/password/reset", payload("654321"), 429)
		if read(active.ID).PasswordHash != original { t.Fatal("exhausted OTP changed password") }
		seedOTP(active, "reset", "654321")
		call("/api/users/password/reset", payload("000000"), 400)
		call("/api/users/password/reset", payload("000000"), 400)
		call("/api/users/password/reset", payload("654321"), 200)
		if err := bcrypt.CompareHashAndPassword([]byte(read(active.ID).PasswordHash), []byte("new-local-otp-test-password")); err != nil {
			t.Fatal("valid third attempt did not change password")
		}
		call("/api/users/password/reset", payload("654321"), 400)
	})
}
