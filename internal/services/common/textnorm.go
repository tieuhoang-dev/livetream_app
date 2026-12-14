package common

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func stripVietnameseMarks(value string, keepDigits bool) string {
	var key strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(value)) {
		if r == 'đ' {
			r = 'd'
		}
		if (unicode.IsLetter(r) || (keepDigits && unicode.IsDigit(r))) && !unicode.Is(unicode.Mn, r) {
			key.WriteRune(r)
		}
	}
	return key.String()
}

func ProvinceKey(value string) string {
	text := stripVietnameseMarks(value, false)
	for _, prefix := range []string{"thanhpho", "tinh"} {
		text = strings.TrimPrefix(text, prefix)
	}
	for _, suffix := range []string{"province", "city", "municipality"} {
		text = strings.TrimSuffix(text, suffix)
	}
	return text
}

// AreaKey normalizes district/ward names while preserving digits (e.g. Quận 1 vs Quận 10).
func AreaKey(value string) string {
	text := stripVietnameseMarks(value, true)
	for _, prefix := range []string{"thanhpho", "thixa", "thitran", "district", "quan", "huyen", "phuong", "ward", "xa"} {
		if strings.HasPrefix(text, prefix) {
			return strings.TrimPrefix(text, prefix)
		}
	}
	return text
}

func FirstAddressPart(parts ...string) string {
	for _, part := range parts {
		if value := strings.TrimSpace(part); value != "" {
			return value
		}
	}
	return ""
}

func LimitedAddress(value string, limit int) string {
	letters := []rune(strings.TrimSpace(value))
	if len(letters) > limit {
		letters = letters[:limit]
	}
	return string(letters)
}
