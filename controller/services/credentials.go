package services

import (
	"context"
	"errors"
	"log"
	"strings"
	"unicode/utf8"

	driver "github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"livesteam_app/config"
	"livesteam_app/utils"
)

var (
	ErrInvalidCredentials = errors.New("invalid_credentials")
	ErrPasswordTooShort = errors.New("password_too_short")
	ErrPasswordTooLong = errors.New("password_too_long")
	ErrWeakPassword = errors.New("weak_password")
	ErrInvalidPasswordEncoding = errors.New("invalid_password_encoding")
	ErrEmailQueueBusy = errors.New("email_queue_busy")
)

// Valid bcrypt cost-10 hash of a dummy password, not an account credential.
// Always discard the comparison result for missing accounts.
const dummyPasswordHash = "$2b$10$abcdefghijklmnopqrstuuOsiRqAFzAvkF74mRV75/t8UvOGz.sMW"

func dummyPasswordCheck(password string) {
	_ = bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte(password))
}

// Local starter blocklist, not a comprehensive breached-password database.
var commonPasswords = map[string]struct{}{
	"123456789012345": {}, "1234567890123456": {},
	"passwordpassword": {}, "password123456789": {},
	"qwertyuiopasdfgh": {}, "qwertyuiopasdfghjkl": {},
	"123456789123456789": {}, "1234567890abcdef": {},
	"iloveyouiloveyou": {}, "adminadminadmin": {},
	"letmeinletmeinletmein": {}, "correcthorsebatterystaple": {},
}

func ValidatePassword(password string) error {
	if !utf8.ValidString(password) { return ErrInvalidPasswordEncoding }
	if len(password) > 72 { return ErrPasswordTooLong }
	if utf8.RuneCountInString(password) < 15 { return ErrPasswordTooShort }
	normalized := strings.ToLower(strings.TrimSpace(password))
	if normalized == "" { return ErrWeakPassword }
	if _, ok := commonPasswords[normalized]; ok { return ErrWeakPassword }
	// Reject short repeating patterns (including a single repeated character).
	runes := []rune(normalized)
	for period := 1; period <= 4 && period < len(runes); period++ {
		repeated := true
		for i := period; i < len(runes); i++ {
			if runes[i] != runes[i%period] { repeated = false; break }
		}
		if repeated { return ErrWeakPassword }
	}
	return nil
}

// Authentication queries must not log SQL driver errors containing submitted
// emails, duplicate values, or secrets. Other database logging is unchanged.
func credentialDB(ctx context.Context) *gorm.DB {
	return config.DB.WithContext(ctx).Session(&gorm.Session{Logger: logger.Default.LogMode(logger.Silent)})
}

func duplicateAccount(err error) bool {
	var mysqlErr *driver.MySQLError
	return errors.Is(err, gorm.ErrDuplicatedKey) || (errors.As(err, &mysqlErr) && mysqlErr.Number == 1062)
}

// Bound concurrent outbound calls. Reserve even for nonexistent accounts so
// saturation does not directly reveal account existence. No unbounded queue.
var otpEmailSlots = make(chan struct{}, 32)

func reserveEmailSlot() (func(), error) {
	select {
	case otpEmailSlots <- struct{}{}:
		return func() { <-otpEmailSlots }, nil
	default:
		return nil, ErrEmailQueueBusy
	}
}

func dispatchOTP(email, otp string, release func()) {
	go func() {
		defer release()
		if err := utils.SendVerificationEmail(email, otp); err != nil {
			// Provider errors and recipients may include private information.
			log.Print("OTP email delivery failed")
		}
	}()
}
