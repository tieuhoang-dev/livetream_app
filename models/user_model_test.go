package models

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestUserCredentialJSONRedaction(t *testing.T) {
	now := time.Now()
	u := User{ID:"id", Username:"public", Email:"private@example.invalid", PasswordHash:"secret-password-hash", VerificationCodeHash:"secret-verify-hash", VerificationExpiresAt:&now, PasswordResetCodeHash:"secret-reset-hash", PasswordResetExpiresAt:&now}
	for _, value := range []any{u, &u, []User{u}, map[string]any{"user":u}} {
		raw, err := json.Marshal(value)
		if err != nil { t.Fatal(err) }
		for _, forbidden := range []string{"email","fullname","role","is_verified","status","wallets","created_at","updated_at","private@example.invalid","password_hash", "verification_code_hash", "verification_expires_at", "password_reset_code_hash", "password_reset_expires_at", "secret-password-hash", "secret-verify-hash", "secret-reset-hash"} {
			if strings.Contains(string(raw), forbidden) { t.Fatalf("JSON exposes %s", forbidden) }
		}
	}
	raw, err := json.Marshal(u.PublicProfile())
	if err != nil { t.Fatal(err) }
	var profile map[string]any
	if err := json.Unmarshal(raw, &profile); err != nil { t.Fatal(err) }
	if len(profile) != 3 || profile["id"] != "id" || profile["username"] != "public" {
		t.Fatal("public user must contain exactly the allowlisted fields")
	}
}
