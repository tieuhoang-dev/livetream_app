package services

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"livesteam_app/config"
	"livesteam_app/models"
	"livesteam_app/utils"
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
	var existingUser models.User
	if err := config.DB.WithContext(ctx).Where("email = ?", email).First(&existingUser).Error; err == nil {
		return gorm.ErrRegistered
	} else if err != gorm.ErrRecordNotFound {
		return err
	}
	if err := otpSendQuota(ctx, email); err != nil {
		return err
	}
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
	if err := config.DB.WithContext(ctx).Create(&user).Error; err != nil {
		return err
	}
	go func() {
		utils.SendVerificationEmail(user.Email, otp)
	}()
	return nil
}
func VerifyUser(email, code string) error {
	return VerifyUserContext(context.Background(), email, code)
}

func VerifyUserContext(ctx context.Context, email, code string) error {
	var user models.User
	if err := config.DB.WithContext(ctx).Where("email = ?", email).First(&user).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return errors.New("user_not_found")
		}
		return err
	}

	if user.IsVerified {
		return errors.New("user_already_verified")
	}
	used, err := reserveOTPAttempt(ctx, "verify", user.ID, user.VerificationCodeHash, code, user.VerificationExpiresAt)
	if err != nil {
		return err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.VerificationCodeHash), []byte(code)); err != nil {
		if used == maxOTPAttempts {
			return ErrOTPAttemptsExhausted
		}
		return errInvalidOTP
	}

	// A concurrent resend must not allow a previously read OTP to verify.
	result := config.DB.WithContext(ctx).Model(&models.User{}).
		Where("id = ? AND is_verified = ? AND verification_code_hash = ? AND verification_expires_at > ?", user.ID, false, user.VerificationCodeHash, time.Now()).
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
	if err := loginEmailQuota(ctx, email); err != nil {
		return "", err
	}
	if config.DB == nil {
		return "", errors.New("database_error")
	}
	var user models.User
	if err := config.DB.WithContext(ctx).Where("email = ?", email).First(&user).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return "", errors.New("user_not_found")
		}
		return "", errors.New("database_error")
	}
	if err := loginAccountQuota(ctx, user.ID); err != nil {
		return "", err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return "", errors.New("invalid_password")
	}
	if !user.IsVerified {
		return "", errors.New("user_not_verified")
	}
	token, err := utils.GenerateJWT(user.ID, user.Role, user.Username)
	if err != nil {
		return "", errors.New("failed_to_generate_token")
	}
	return token, nil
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
	if err := config.DB.Save(&user).Error; err != nil {
		return errors.New("failed_to_update_profile")
	}
	return nil
}
func ResetPasswordRequest(email string) error {
	return ResetPasswordRequestContext(context.Background(), email)
}

func ResetPasswordRequestContext(ctx context.Context, email string) error {
	var user models.User
	err := config.DB.WithContext(ctx).Where("email = ?", email).First(&user).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return errors.New("user_not_found")
		}
		return errors.New("database_error")
	}
	if !user.IsVerified {
		return errors.New("user_not_verified")
	}
	if err := otpSendQuota(ctx, user.Email); err != nil {
		return err
	}
	otp, err := generateOTP()
	if err != nil {
		return errors.New("failed_to_generate_otp")
	}
	otpHash, err := bcrypt.GenerateFromPassword([]byte(otp), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	otpExpiresAt := time.Now().Add(time.Minute * 15)
	user.PasswordResetCodeHash = string(otpHash)
	user.PasswordResetExpiresAt = &otpExpiresAt
	if err := config.DB.WithContext(ctx).Model(&user).Updates(map[string]interface{}{
		"password_reset_code_hash":  user.PasswordResetCodeHash,
		"password_reset_expires_at": user.PasswordResetExpiresAt,
	}).Error; err != nil {
		return errors.New("failed_to_update_user")
	}
	if err := utils.SendVerificationEmail(user.Email, otp); err != nil {
		return errors.New("email_delivery_failed")
	}
	return nil
}
func ResetPassword(email, code, newPassword string) error {
	return ResetPasswordContext(context.Background(), email, code, newPassword)
}

func ResetPasswordContext(ctx context.Context, email, code, newPassword string) error {
	var user models.User
	if err := config.DB.WithContext(ctx).Where("email = ?", email).First(&user).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return errors.New("user_not_found")
		}
		return errors.New("database_error")
	}
	if !user.IsVerified {
		return errors.New("user_not_verified")
	}
	used, err := reserveOTPAttempt(ctx, "reset", user.ID, user.PasswordResetCodeHash, code, user.PasswordResetExpiresAt)
	if err != nil {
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
	result := config.DB.WithContext(ctx).Model(&models.User{}).
		Where("id = ? AND password_reset_code_hash = ? AND password_reset_expires_at > ?", user.ID, user.PasswordResetCodeHash, time.Now()).
		Updates(map[string]interface{}{
			"password_hash":             string(hashedPassword),
			"password_reset_code_hash":  "",
			"password_reset_expires_at": nil,
		})
	if result.Error != nil {
		return errors.New("failed_to_update_user")
	}
	if result.RowsAffected != 1 {
		return errors.New("invalid_otp")
	}
	return nil
}
func UpdateUserAvatar(userID string, avatarURL string) error {
	err := config.DB.Model(&models.User{}).
		Where("id = ?", userID).
		Update("avatar", avatarURL).Error
	return err
}

// ResendVerification issues a new verification OTP only for pending accounts.
func ResendVerification(ctx context.Context, email string) error {
	var user models.User
	if err := config.DB.WithContext(ctx).Where("email = ?", email).First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.New("user_not_found")
		}
		return errors.New("database_error")
	}
	if user.IsVerified {
		return errors.New("user_already_verified")
	}
	if user.Status != "pending" {
		return errors.New("user_not_pending")
	}
	if err := otpSendQuota(ctx, user.Email); err != nil {
		return err
	}
	otp, err := generateOTP()
	if err != nil { return errors.New("failed_to_generate_otp") }
	hash, err := bcrypt.GenerateFromPassword([]byte(otp), bcrypt.DefaultCost)
	if err != nil { return err }
	expires := time.Now().Add(15*time.Minute)
	result := config.DB.WithContext(ctx).Model(&models.User{}).
		Where("id = ? AND is_verified = ? AND status = ?", user.ID, false, "pending").
		Updates(map[string]interface{}{
			"verification_code_hash": string(hash),
			"verification_expires_at": expires,
		})
	if result.Error != nil { return errors.New("failed_to_update_user") }
	if result.RowsAffected != 1 { return errors.New("user_not_pending") }
	if err := utils.SendVerificationEmail(user.Email, otp); err != nil {
		return errors.New("email_delivery_failed")
	}
	return nil
}
