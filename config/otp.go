package config

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// OTPGlobalDailyLimit is a budget for issuance requests, not delivered emails.
func OTPGlobalDailyLimit() (int, error) {
	raw := strings.TrimSpace(os.Getenv("OTP_GLOBAL_DAILY_LIMIT"))
	if raw == "" {
		return 100, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 100000 {
		return 0, errors.New("OTP_GLOBAL_DAILY_LIMIT must be an integer from 1 to 100000")
	}
	return n, nil
}
