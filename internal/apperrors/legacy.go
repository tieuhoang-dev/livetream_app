package apperrors

import (
	"errors"
	"net/http"

	"gorm.io/gorm"
)

// legacyReservedStatus retains older domain error codes kept for compatibility.
func legacyReservedStatus(code string) (int, bool) {
	switch code {
	case "invalid_action":
		return http.StatusBadRequest, true
	case "product_in_use", "shipping_not_configured":
		return http.StatusConflict, true
	default:
		return 0, false
	}
}

// LegacyUserHTTP preserves the established human-readable error contract for
// register, verify, login, and profile endpoints tested by Postman/Studio.
func LegacyUserHTTP(err error) (int, string) {
	if errors.Is(err, gorm.ErrRegistered) {
		return http.StatusConflict, "Email đã được sử dụng"
	}
	switch err.Error() {
	case "user_not_found":
		return http.StatusBadRequest, "User not found"
	case "user_already_verified":
		return http.StatusBadRequest, "User already verified"
	case "otp_expired":
		return http.StatusBadRequest, "Verification code has expired"
	case "invalid_otp":
		return http.StatusBadRequest, "Invalid verification code"
	case "invalid_password":
		return http.StatusBadRequest, "Invalid password"
	case "user_not_verified":
		return http.StatusBadRequest, "User not verified"
	case "failed_to_update_profile":
		return http.StatusInternalServerError, "Failed to update profile"
	default:
		return http.StatusInternalServerError, "Database error"
	}
}
