package services

import (
	"livesteam_app/internal/audit"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"livesteam_app/config"
	"livesteam_app/models"
	"livesteam_app/internal/session"
	"math/big"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

func generateOTP() (string, error) {
	max := big.NewInt(1000000)
	n, err := rand.Int(rand.Reader, max)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n), nil
}
func RegisterUser(username, email, password string) error {
	return RegisterUserContext(context.Background(), username, email, password)
}

func RegisterUserContext(ctx context.Context, username, email, password string) error {
	if err := ValidatePassword(password); err != nil { return err }
	var existing models.User
	lookupErr := credentialDB(ctx).Select("email").Where("email = ?", email).First(&existing).Error
	if lookupErr != nil && !errors.Is(lookupErr, gorm.ErrRecordNotFound) { return errors.New("database_error") }
	destination := email
	if lookupErr == nil { destination = existing.Email }
	if err := otpIssuanceQuota(ctx, destination); err != nil { return err }
	release, err := reserveEmailSlot()
	if err != nil { return err }
	handedOff := false
	defer func() { if !handedOff { release() } }()
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	otp, err := generateOTP()
	if err != nil {
		return err
	}
	otpHash, err := bcrypt.GenerateFromPassword([]byte(otp), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	otpExpiresAt := time.Now().Add(time.Minute * 15)
	user := models.User{
		ID:                    uuid.New().String(),
		Username:              username,
		Email:                 email,
		PasswordHash:          string(hashedPassword),
		IsVerified:            false,
		VerificationCodeHash:  string(otpHash),
		VerificationExpiresAt: &otpExpiresAt,
		Status:                "pending",
		Role:                  "user",
	}
	if err := credentialDB(ctx).Create(&user).Error; err != nil {
		if duplicateAccount(err) { return nil }
		return errors.New("database_error")
	}
	dispatchOTP(user.Email, otp, release)
	handedOff = true
	return nil
}
func VerifyUser(email, code string) error {
	return VerifyUserContext(context.Background(), email, code)
}

func VerifyUserContext(ctx context.Context, email, code string) error {
	var user models.User
	if err := credentialDB(ctx).Where("email = ?", email).First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) { return errInvalidOTP }
		return errors.New("database_error")
	}
	if user.IsVerified || user.Status != "pending" { return errInvalidOTP }
	used, err := reserveOTPAttempt(ctx, "verify", user.ID, user.VerificationCodeHash, code, user.VerificationExpiresAt)
	if err != nil {
		if errors.Is(err, errOTPExpired) { return errInvalidOTP }
		return err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.VerificationCodeHash), []byte(code)); err != nil {
		if used == maxOTPAttempts {
			return ErrOTPAttemptsExhausted
		}
		return errInvalidOTP
	}

	// A concurrent resend must not allow a previously read OTP to verify.
	result := credentialDB(ctx).Model(&models.User{}).
		Where("id = ? AND is_verified = ? AND status = ? AND verification_code_hash = ? AND verification_expires_at > ?", user.ID, false, "pending", user.VerificationCodeHash, time.Now()).
		Updates(map[string]interface{}{
			"is_verified": true, "status": "active",
			"verification_code_hash": "", "verification_expires_at": nil,
		})
	if result.Error != nil {
		return errors.New("failed_to_update_user")
	}
	if result.RowsAffected != 1 {
		return errors.New("invalid_otp")
	}

	return nil
}
func Login(email, password string) (string, error) {
	return LoginContext(context.Background(), email, password)
}

func LoginContext(ctx context.Context, email, password string) (string, error) {
	pair, err := LoginSessionContext(ctx, email, password, "", "")
	return pair.Access, err
}

func LoginSessionContext(ctx context.Context, email, password, ip, agent string) (session.Pair, error) {
	if err := loginEmailQuota(ctx, email); err != nil {
		return session.Pair{}, err
	}
	if config.DB == nil {
		return session.Pair{}, errors.New("database_error")
	}
	var user models.User
	err := credentialDB(ctx).Where("email = ?", email).First(&user).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return session.Pair{}, errors.New("database_error")
	}
	missing := errors.Is(err, gorm.ErrRecordNotFound)
	accountID := user.ID
	if missing {
		id, err := emailQuotaID(email)
		if err != nil { return session.Pair{}, err }
		accountID = "missing:"+id
	}
	if err := loginAccountQuota(ctx, accountID); err != nil { return session.Pair{}, err }
	if missing {
		dummyPasswordCheck(password)
		return session.Pair{}, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return session.Pair{}, ErrInvalidCredentials
	}
	if user.Status != "active" && user.IsVerified { return session.Pair{}, ErrInvalidCredentials }
	if !user.IsVerified {
		return session.Pair{}, errors.New("user_not_verified")
	}
	return session.Create(ctx, user, ip, agent)
}
func SetupProfile(ID string, fullname string, avatar string) error {
	var user models.User
	err := config.DB.Where("id = ?", ID).First(&user).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return errors.New("user_not_found")
		}
		return errors.New("database_error")
	}
	user.Fullname = fullname
	user.Avatar = avatar
	if err := config.DB.Model(&models.User{}).Where("id = ?", ID).Updates(map[string]interface{}{"fullname": fullname, "avatar": avatar}).Error; err != nil {
		return errors.New("failed_to_update_profile")
	}
	return nil
}
func ResetPasswordRequest(email string) error {
	return ResetPasswordRequestContext(context.Background(), email)
}

func ResetPasswordRequestContext(ctx context.Context, email string) error {
	return issueAccountOTP(ctx, email, "reset")
}

func ResetPassword(email, code, newPassword string) error {
	return ResetPasswordContext(context.Background(), email, code, newPassword)
}

func ResetPasswordContext(ctx context.Context, email, code, newPassword string) error {
	if err := ValidatePassword(newPassword); err != nil { return err }
	var user models.User
	if err := credentialDB(ctx).Where("email = ?", email).First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) { return errInvalidOTP }
		return errors.New("database_error")
	}
	if !user.IsVerified || user.Status != "active" { return errInvalidOTP }
	used, err := reserveOTPAttempt(ctx, "reset", user.ID, user.PasswordResetCodeHash, code, user.PasswordResetExpiresAt)
	if err != nil {
		if errors.Is(err, errOTPExpired) { return errInvalidOTP }
		return err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordResetCodeHash), []byte(code)); err != nil {
		if used == maxOTPAttempts {
			return ErrOTPAttemptsExhausted
		}
		return errInvalidOTP
	}
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	var revoked []string
	err = credentialDB(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&models.User{}).
			Where("id = ? AND is_verified = ? AND status = ? AND password_reset_code_hash = ? AND password_reset_expires_at > ?", user.ID, true, "active", user.PasswordResetCodeHash, time.Now()).
			Updates(map[string]interface{}{"password_hash":string(hashedPassword),"password_reset_code_hash":"","password_reset_expires_at":nil})
		if result.Error != nil { return errors.New("failed_to_update_user") }
		if result.RowsAffected != 1 { return errInvalidOTP }
		var err error
		revoked,err=session.RevokeAllTx(tx,user.ID,"password_reset")
		return err
	})
	if err != nil { return err }
	audit.Record(audit.PasswordReset,audit.Fields{UserID:user.ID,Scope:"password_reset",Count:len(revoked)})
	session.AuditRevocations(user.ID,revoked,"password_reset")
	session.Notify(revoked)
	return nil
}

func UpdateUserAvatar(userID string, avatarURL string) error {
	err := config.DB.Model(&models.User{}).
		Where("id = ?", userID).
		Update("avatar", avatarURL).Error
	return err
}

// ResendVerification has the same public result for eligible and unknown accounts.
func ResendVerification(ctx context.Context, email string) error {
	return issueAccountOTP(ctx, email, "verify")
}

func issueAccountOTP(ctx context.Context, email, purpose string) error {
	var user models.User
	err := credentialDB(ctx).Where("email = ?", email).First(&user).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.New("database_error")
	}
	found := err == nil
	destination := email
	if found { destination = user.Email }
	if err := otpIssuanceQuota(ctx, destination); err != nil { return err }
	release, err := reserveEmailSlot()
	if err != nil { return err }
	handedOff := false
	defer func() { if !handedOff { release() } }()

	// Comparable bcrypt work for eligible and ineligible accounts.
	otp, err := generateOTP()
	if err != nil { return errors.New("failed_to_generate_otp") }
	hash, err := bcrypt.GenerateFromPassword([]byte(otp), bcrypt.DefaultCost)
	if err != nil { return errors.New("failed_to_generate_otp") }
	expires := time.Now().Add(15*time.Minute)
	var result *gorm.DB
	if purpose == "verify" && found && !user.IsVerified && user.Status == "pending" {
		result = credentialDB(ctx).Model(&models.User{}).
			Where("id = ? AND is_verified = ? AND status = ?", user.ID, false, "pending").
			Updates(map[string]interface{}{"verification_code_hash": string(hash), "verification_expires_at": expires})
	} else if purpose == "reset" && found && user.IsVerified && user.Status == "active" {
		result = credentialDB(ctx).Model(&models.User{}).
			Where("id = ? AND is_verified = ? AND status = ?", user.ID, true, "active").
			Updates(map[string]interface{}{"password_reset_code_hash": string(hash), "password_reset_expires_at": expires})
	}
	if result == nil { return nil }
	if result.Error != nil { return errors.New("failed_to_update_user") }
	if result.RowsAffected != 1 { return nil }
	dispatchOTP(user.Email, otp, release)
	handedOff = true
	return nil
}
