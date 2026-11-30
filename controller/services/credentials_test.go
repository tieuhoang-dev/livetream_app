package services

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestPasswordPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, password string
		want error
	}{
		{"14 characters", "abcdefghijklmN", ErrPasswordTooShort},
		{"15 characters", "abcdefghijklmNO", nil},
		{"spaces allowed", "a calm winter morning", nil},
		{"unicode", "mật khẩu dài và an toàn", nil},
		{"72 bytes", strings.Repeat("界", 23)+"abc", nil},
		{"73 bytes", strings.Repeat("界", 23)+"abcd", ErrPasswordTooLong},
		{"common", "passwordpassword", ErrWeakPassword},
		{"repeated", strings.Repeat("abc", 6), ErrWeakPassword},
		{"blank", strings.Repeat(" ", 15), ErrWeakPassword},
		{"invalid utf8", strings.Repeat("a", 15)+string([]byte{0xff}), ErrInvalidPasswordEncoding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidatePassword(tc.password); !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
}

func TestDummyPasswordHash(t *testing.T) {
	cost, err := bcrypt.Cost([]byte(dummyPasswordHash))
	if err != nil || cost != bcrypt.DefaultCost {
		t.Fatalf("dummy hash cost=%d err=%v", cost, err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte("dummy-not-a-real-account-password")); err != nil {
		t.Fatal("dummy hash is invalid")
	}
}

func TestOTPEmailConcurrencyBound(t *testing.T) {
	var releases []func()
	defer func() { for _, release := range releases { release() } }()
	for i := 0; i < cap(otpEmailSlots); i++ {
		release, err := reserveEmailSlot()
		if err != nil { t.Fatal(err) }
		releases = append(releases, release)
	}
	if _, err := reserveEmailSlot(); !errors.Is(err, ErrEmailQueueBusy) {
		t.Fatal("email admission did not reject saturation")
	}
}
