package controllers

import (
	"livesteam_app/internal/audit"
	"livesteam_app/controller/services"
	"livesteam_app/utils"
	"livesteam_app/middlewares"
	"net/http"

	"github.com/gin-gonic/gin"
)

func RegisterUser(c *gin.Context) {
	var input struct {
		Username string `json:"username" binding:"required"`
		Email    string `json:"email" binding:"required,email"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	err := services.RegisterUserContext(services.WithOTPSource(c.Request.Context(), c.ClientIP()), input.Username, input.Email, input.Password)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "If registration is eligible, a verification code will be sent.",
	})
	return
}

func VerifyUser(c *gin.Context) {
	var input struct {
		Email string `json:"email" binding:"required,email"`
		Code  string `json:"code" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	err := services.VerifyUserContext(c.Request.Context(), input.Email, input.Code)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "User verified successfully",
	})
	return

}
func Login(c *gin.Context) {
	if !sessionOriginAllowed(c) { rejectSessionOrigin(c); return }
	c.Header("Cache-Control","no-store")
	var input struct {
		Email    string `json:"email" binding:"required,email"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	pair, err := services.LoginSessionContext(c.Request.Context(), input.Email, input.Password, c.ClientIP(), c.Request.UserAgent())
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		writeServiceError(c, err)
		return
	}
	writeSessionPair(c, pair)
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
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	err := services.ResetPasswordRequestContext(services.WithOTPSource(c.Request.Context(), c.ClientIP()), input.Email)
	if err != nil {
		if writeAccountLimitError(c, err) { return }
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "If the account is eligible, a verification code will be sent.",
	})
}
func ResetPassword(c *gin.Context) {
	var input struct {
		Email       string `json:"email" binding:"required,email"`
		Code        string `json:"code" binding:"required"`
		NewPassword string `json:"new_password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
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
	url, err := utils.UploadImage(c, "file", "avatars", userID)
	if err != nil {
		c.JSON(utils.UploadErrorStatus(err), gin.H{"error": err.Error()})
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
	event:=audit.Event("")
	status:=429
	switch err{
	case services.ErrAccountRateLimited:event=audit.AccountLimit
	case services.ErrOTPCooldown:event=audit.OTPCooldown
	case services.ErrOTPAttemptsExhausted:event=audit.OTPAttempts
	case services.ErrOTPIssuanceLimit:event=audit.OTPIssuance
	case services.ErrAccountLimiterUnavailable:event=audit.DependencyUnavailable;status=503
	}
	if event!=""{scope:="otp";if c.FullPath()=="/api/users/login"{scope="login"};audit.Record(event,middlewares.AuditFields(c,scope,status));middlewares.MarkSecurityAudit(c)}
	switch err {
	case services.ErrAccountRateLimited, services.ErrOTPCooldown:
		// Conservative upper bound until the next token is available.
		c.Header("Retry-After", "60")
		writeServiceError(c, err)
		return true
	case services.ErrOTPAttemptsExhausted, services.ErrOTPIssuanceLimit, services.ErrAccountLimiterUnavailable:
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
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request"})
		return
	}
	if err := services.ResendVerification(services.WithOTPSource(c.Request.Context(), c.ClientIP()), input.Email); err != nil {
		if !writeAccountLimitError(c, err) {
			writeServiceError(c, err)
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "message": "If the account is eligible, a verification code will be sent."})
}
