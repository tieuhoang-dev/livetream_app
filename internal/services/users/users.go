package users

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/auth"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/mailer"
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
	var existingUser models.User
	if err := database.DB.Select("id").Where("email = ?", email).Take(&existingUser).Error; err == nil {
		return gorm.ErrRegistered
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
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
	if err := database.DB.Create(&user).Error; err != nil {
		return err
	}
	go func() {
		mailer.SendVerificationEmail(user.Email, otp)
	}()
	return nil
}

func VerifyUser(email, code string) error {
	var user models.User
	err := database.DB.Select("id", "is_verified", "verification_code_hash", "verification_expires_at").
		Where("email = ?", email).Take(&user).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.New("user_not_found")
		}
		return err
	}

	if user.IsVerified {
		return errors.New("user_already_verified")
	}
	if user.VerificationExpiresAt == nil || time.Now().After(*user.VerificationExpiresAt) {
		return errors.New("otp_expired")
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.VerificationCodeHash), []byte(code)); err != nil {
		return errors.New("invalid_otp")
	}

	if err := database.DB.Model(&user).Updates(map[string]interface{}{
		"is_verified":             true,
		"status":                  "active",
		"verification_code_hash":  "",
		"verification_expires_at": nil,
	}).Error; err != nil {
		return errors.New("failed_to_update_user")
	}

	return nil
}

func Login(email, password string) (string, error) {
	var user models.User
	err := database.DB.Select("id", "username", "role", "password_hash", "is_verified").
		Where("email = ?", email).Take(&user).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", errors.New("user_not_found")
		}
		return "", errors.New("database_error")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return "", errors.New("invalid_password")
	}
	if !user.IsVerified {
		return "", errors.New("user_not_verified")
	}
	token, err := auth.GenerateJWT(user.ID, user.Role, user.Username)
	if err != nil {
		return "", errors.New("failed_to_generate_token")
	}
	return token, nil
}

func SetupProfile(ID string, fullname string, avatar string) error {
	result := database.DB.Model(&models.User{}).Where("id = ?", ID).Updates(map[string]interface{}{
		"fullname": fullname,
		"avatar":   avatar,
	})
	if result.Error != nil {
		return errors.New("failed_to_update_profile")
	}
	if result.RowsAffected == 0 {
		var existing models.User
		if err := database.DB.Select("id").Where("id = ?", ID).Take(&existing).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.New("user_not_found")
			}
			return errors.New("database_error")
		}
	}
	return nil
}

func ResetPasswordRequest(email string) error {
	var user models.User
	err := database.DB.Select("id", "is_verified").Where("email = ?", email).Take(&user).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.New("user_not_found")
		}
		return errors.New("database_error")
	}
	if !user.IsVerified {
		return errors.New("user_not_verified")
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
	if err := database.DB.Model(&user).Updates(map[string]interface{}{
		"password_reset_code_hash":  string(otpHash),
		"password_reset_expires_at": &otpExpiresAt,
	}).Error; err != nil {
		return errors.New("failed_to_update_user")
	}
	if err := mailer.SendVerificationEmail(email, otp); err != nil {
		return errors.New("email_delivery_failed")
	}
	return nil
}

func ResetPassword(email, code, newPassword string) error {
	var user models.User
	err := database.DB.Select("id", "is_verified", "password_reset_code_hash", "password_reset_expires_at").
		Where("email = ?", email).Take(&user).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errors.New("user_not_found")
		}
		return errors.New("database_error")
	}
	if !user.IsVerified {
		return errors.New("user_not_verified")
	}
	if user.PasswordResetExpiresAt == nil || time.Now().After(*user.PasswordResetExpiresAt) {
		return errors.New("otp_expired")
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordResetCodeHash), []byte(code)); err != nil {
		return errors.New("invalid_otp")
	}
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	result := database.DB.Model(&models.User{}).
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
	return database.DB.Model(&models.User{}).
		Where("id = ?", userID).
		Update("avatar", avatarURL).Error
}
