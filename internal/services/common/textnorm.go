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
	return provinceKey(value, false)
}

// ProvinceKeyStrict keeps digits so carrier test entries such as "Hà Nội 02"
// do not collide with the real "Hà Nội" when an exact match is required.
func ProvinceKeyStrict(value string) string {
	return provinceKey(value, true)
}

func provinceKey(value string, keepDigits bool) string {
	text := stripVietnameseMarks(value, keepDigits)
	for _, prefix := range []string{"thanhpho", "tinh", "tp"} {
		if strings.HasPrefix(text, prefix) {
			text = strings.TrimPrefix(text, prefix)
			break
		}
	}
	for _, suffix := range []string{"province", "city", "municipality"} {
		text = strings.TrimSuffix(text, suffix)
	}
	return text
}

func trimLeadingZeroDigits(value string) string {
	if value == "" {
		return ""
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return value
		}
	}
	trimmed := strings.TrimLeft(value, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

// AreaKey normalizes district/ward names while preserving digits (e.g. Quận 1 vs Quận 10).
func AreaKey(value string) string {
	text := stripVietnameseMarks(value, true)
	for _, prefix := range []string{"thanhpho", "thixa", "thitran", "district", "quan", "huyen", "phuong", "ward", "xa", "tp", "tx"} {
		if strings.HasPrefix(text, prefix) {
			text = strings.TrimPrefix(text, prefix)
			break
		}
	}
	return trimLeadingZeroDigits(text)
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
