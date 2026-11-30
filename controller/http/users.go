package controllers

import (
	"livesteam_app/controller/services"
	"livesteam_app/utils"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func RegisterUser(c *gin.Context) {
	var input struct {
		Username string `json:"username" binding:"required"`
		Email    string `json:"email" binding:"required,email"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	err := services.RegisterUserContext(c.Request.Context(), input.Username, input.Email, input.Password)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		if err == gorm.ErrRegistered {
			c.JSON(http.StatusConflict, gin.H{"error": "Email đã được sử dụng"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "User registered successfully. Please check your email for the verification code.",
	})
	return
}

func VerifyUser(c *gin.Context) {
	var input struct {
		Email string `json:"email" binding:"required,email"`
		Code  string `json:"code" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	err := services.VerifyUserContext(c.Request.Context(), input.Email, input.Code)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		if err.Error() == "user_not_found" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "User not found"})
		} else if err.Error() == "user_already_verified" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "User already verified"})
		} else if err.Error() == "otp_expired" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Verification code has expired"})
		} else if err.Error() == "invalid_otp" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid verification code"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "User verified successfully",
	})
	return

}
func Login(c *gin.Context) {
	var input struct {
		Email    string `json:"email" binding:"required,email"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	token, err := services.LoginContext(c.Request.Context(), input.Email, input.Password)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		if err.Error() == "user_not_found" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "User not found"})
		} else if err.Error() == "invalid_password" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid password"})
		} else if err.Error() == "user_not_verified" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "User not verified"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status": "success",
		"token":  token,
	})
	return
}
func UpdateProfile(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		return
	}
	var input struct {
		Fullname string `json:"fullname" binding:"required"`
		Avatar   string `json:"avatar" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	err := services.SetupProfile(userID, input.Fullname, input.Avatar)
	if err != nil {
		if err.Error() == "user_not_found" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "User not found"})
		} else if err.Error() == "failed_to_update_profile" {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update profile"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "Profile updated successfully",
	})
}
func ResetPasswordRequest(c *gin.Context) {
	var input struct {
		Email string `json:"email" binding:"required,email"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	err := services.ResetPasswordRequestContext(c.Request.Context(), input.Email)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "Reset password request sent successfully",
	})
}
func ResetPassword(c *gin.Context) {
	var input struct {
		Email       string `json:"email" binding:"required,email"`
		Code        string `json:"code" binding:"required"`
		NewPassword string `json:"new_password" binding:"required,max=72"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	err := services.ResetPasswordContext(c.Request.Context(), input.Email, input.Code, input.NewPassword)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "Password reset successfully",
	})
}
func UploadAvatar(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		return
	}
	url, err := utils.UploadImage(c, "file", "avatars")
	if err != nil {
		status := http.StatusBadRequest
		if err == utils.ErrImageTooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	err = services.UpdateUserAvatar(userID, url)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"url": url})
}

func writeAccountLimitError(c *gin.Context, err error) bool {
	switch err {
	case services.ErrAccountRateLimited, services.ErrOTPCooldown:
		// Conservative upper bound until the next token is available.
		c.Header("Retry-After", "60")
		writeServiceError(c, err)
		return true
	case services.ErrOTPAttemptsExhausted, services.ErrAccountLimiterUnavailable:
		writeServiceError(c, err)
		return true
	default:
		return false
	}
}

func ResendVerification(c *gin.Context) {
	var input struct {
		Email string `json:"email" binding:"required,email"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := services.ResendVerification(c.Request.Context(), input.Email); err != nil {
		if !writeAccountLimitError(c, err) {
			writeServiceError(c, err)
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "message": "Verification code sent successfully"})
}
