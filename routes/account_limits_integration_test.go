package routes_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
		t.Cleanup(func(){ db.Exec("DELETE FROM refresh_tokens WHERE session_id IN (SELECT id FROM sessions WHERE user_id = ?)",id); db.Where("user_id = ?",id).Delete(&models.Session{}); db.Where("id = ?", id).Delete(&models.User{}) })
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
	call := func(path string, data gin.H, want int) string {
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
		if want == 429 && !strings.Contains(rec.Body.String(),"otp_issuance_limit") && path != "/api/users/verify" && path != "/api/users/password/reset" && rec.Header().Get("Retry-After") != "60" {
			t.Fatal("missing account retry hint")
		}
		if want == 429 && (path == "/api/users/verify" || path == "/api/users/password/reset") {
			if !strings.Contains(rec.Body.String(), "otp_attempts_exhausted") || rec.Header().Get("Retry-After") != "" {
				t.Fatalf("expected permanent challenge exhaustion, got %s", rec.Body.String())
			}
		}
		return rec.Body.String()
	}
	read := func(id string) models.User {
		t.Helper()
		var u models.User
		if err := db.First(&u, "id = ?", id).Error; err != nil { t.Fatal(err) }
		return u
	}
	for i := 0; i < 5; i++ {
		call("/api/users/login", gin.H{"email":active.Email, "password":"wrong"}, 401)
	}
	call("/api/users/login", gin.H{"email":strings.ToUpper(active.Email), "password":password}, 429)
	call("/api/users/login", gin.H{"email":other.Email, "password":password}, 200)
	// No real mail credentials: accepted issuance writes OTP and returns a generic 200.
	call("/api/users/password/reset-request", gin.H{"email":active.Email}, 200)
	before := read(active.ID)
	if before.PasswordResetCodeHash == "" || before.PasswordResetExpiresAt == nil || !before.PasswordResetExpiresAt.After(time.Now()) {
		t.Fatal("first reset did not issue OTP")
	}
	call("/api/users/password/reset-request", gin.H{"email":active.Email}, 429)
	after := read(active.ID)
	if after.PasswordResetCodeHash != before.PasswordResetCodeHash || !after.PasswordResetExpiresAt.Equal(*before.PasswordResetExpiresAt) {
		t.Fatal("rejected reset mutated OTP")
	}
	call("/api/users/verify/resend", gin.H{"email":pending.Email}, 200)
	before = read(pending.ID)
	if before.VerificationCodeHash == "" || before.VerificationExpiresAt == nil {
		t.Fatal("resend did not issue verification OTP")
	}
	call("/api/users/verify/resend", gin.H{"email":pending.Email}, 429)
	after = read(pending.ID)
	if after.VerificationCodeHash != before.VerificationCodeHash || !after.VerificationExpiresAt.Equal(*before.VerificationExpiresAt) {
		t.Fatal("rejected resend mutated OTP")
	}
	call("/api/users/verify/resend", gin.H{"email":other.Email}, 200)

	t.Run("credential enumeration and password policy", func(t *testing.T) {
		existing := fixture(true)
		unknown := uuid.NewString()+"@example.invalid"
		loginWrong := call("/api/users/login", gin.H{"email":existing.Email, "password":"wrong"}, 401)
		loginMissing := call("/api/users/login", gin.H{"email":unknown, "password":"wrong"}, 401)
		if loginWrong != loginMissing || !strings.Contains(loginWrong, "invalid_credentials") {
			t.Fatal("login errors disclose account existence")
		}
		resetKnown := call("/api/users/password/reset-request", gin.H{"email":existing.Email}, 200)
		resetMissing := call("/api/users/password/reset-request", gin.H{"email":unknown}, 200)
		if resetKnown != resetMissing { t.Fatal("reset issuance discloses account existence") }
		call("/api/users/password/reset-request", gin.H{"email":unknown}, 429)
		resendUnknown := uuid.NewString()+"@example.invalid"
		resendPending := fixture(false)
		resendKnown := call("/api/users/verify/resend", gin.H{"email":resendPending.Email}, 200)
		resendMissing := call("/api/users/verify/resend", gin.H{"email":resendUnknown}, 200)
		if resendKnown != resendMissing { t.Fatal("resend discloses account existence") }
		call("/api/users/verify/resend", gin.H{"email":resendUnknown}, 429)
		duplicate := fixture(true)
		newEmail, newName := uuid.NewString()+"@example.invalid", uuid.NewString()
		duplicateResponse := call("/api/users/register", gin.H{"email":duplicate.Email, "username":uuid.NewString(), "password":password}, 200)
		createdResponse := call("/api/users/register", gin.H{"email":newEmail, "username":newName, "password":password}, 200)
		if duplicateResponse != createdResponse { t.Fatal("registration discloses existing email") }
		t.Cleanup(func(){ db.Where("email = ?", newEmail).Delete(&models.User{}) })
		var created models.User
		if err := db.First(&created, "email = ?", newEmail).Error; err != nil || created.IsVerified || created.VerificationCodeHash == "" {
			t.Fatal("new registration did not persist pending user")
		}
		if read(duplicate.ID).PasswordHash != duplicate.PasswordHash { t.Fatal("duplicate registration changed password") }
		weakEmail := uuid.NewString()+"@example.invalid"
		response := call("/api/users/register", gin.H{"email":weakEmail, "username":uuid.NewString(), "password":"123"}, 400)
		if !strings.Contains(response, "password_too_short") { t.Fatal("weak password not rejected") }
		var n int64
		if err := db.Model(&models.User{}).Where("email = ?", weakEmail).Count(&n).Error; err != nil || n != 0 {
			t.Fatal("invalid password created account")
		}
		resetWeak := call("/api/users/password/reset", gin.H{"email":existing.Email,"code":"123456","new_password":"123"}, 400)
		if !strings.Contains(resetWeak, "password_too_short") { t.Fatal("weak reset password not rejected") }
		invalidKnown := call("/api/users/verify", gin.H{"email":existing.Email,"code":"123456"}, 400)
		invalidMissing := call("/api/users/verify", gin.H{"email":unknown,"code":"123456"}, 400)
		if invalidKnown != invalidMissing { t.Fatal("verify errors disclose account existence") }
	})

	t.Run("long-window quota shared by OTP endpoints",func(t *testing.T){
		u:=fixture(false)
		mac:=hmac.New(sha256.New,[]byte(os.Getenv("JWT_SECRET")))
		mac.Write([]byte("account-rate-limit/email/v1\x00"))
		mac.Write([]byte(strings.ToLower(strings.TrimSpace(u.Email))))
		emailID:=hex.EncodeToString(mac.Sum(nil))
		hourKey:="auth:{otp-issuance}:email-hour:"+emailID
		cooldown:="rate_limit:otp_resend:"+emailID
		now,err:=rdb.Time(context.Background()).Result();if err!=nil{t.Fatal(err)}
		for i:=0;i<5;i++{
			if err:=rdb.ZAdd(context.Background(),hourKey,redis.Z{Score:float64(now.UnixMilli()),Member:uuid.NewString()}).Err();err!=nil{t.Fatal(err)}
		}
		t.Cleanup(func(){rdb.Del(context.Background(),hourKey,cooldown)})
		for _,path:=range []string{"/api/users/register","/api/users/verify/resend","/api/users/password/reset-request"}{
			if err:=rdb.Del(context.Background(),cooldown).Err();err!=nil{t.Fatal(err)}
			body:=call(path,gin.H{"email":u.Email,"username":uuid.NewString(),"password":password},429)
			if !strings.Contains(body,"otp_issuance_limit"){t.Fatal("long-window quota not enforced",body)}
		}
		if read(u.ID).VerificationCodeHash!=""{t.Fatal("rejected issuance changed challenge")}
	})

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
