package shipping

import (
	_ "embed"
	"encoding/json"
	"strings"

	"livesteam_app/internal/services/common"
)

//go:embed provinces.json
var provinceData []byte

var provinceNames = func() map[string]string {
	var rows []struct{ Code, Name string }
	if err := json.Unmarshal(provinceData, &rows); err != nil {
		panic(err)
	}
	result := make(map[string]string, len(rows))
	for _, row := range rows {
		result[row.Code] = row.Name
	}
	return result
}()

func ProvinceName(code string) string {
	return provinceNames[code]
}

var isoProvinceCodes = map[string]string{
	"VN-HN": "1", "VN-SG": "79", "VN-HP": "31", "VN-DN": "48", "VN-CT": "92",
	"VN-01": "12", "VN-02": "15", "VN-03": "8", "VN-04": "4", "VN-05": "14",
	"VN-06": "15", "VN-07": "8", "VN-09": "20", "VN-13": "22", "VN-14": "25",
	"VN-18": "37", "VN-20": "33", "VN-21": "38", "VN-22": "40", "VN-23": "42",
	"VN-24": "44", "VN-25": "44", "VN-26": "46", "VN-27": "48", "VN-28": "51",
	"VN-29": "51", "VN-30": "52", "VN-31": "52", "VN-32": "66", "VN-33": "66",
	"VN-34": "56", "VN-35": "68", "VN-36": "56", "VN-37": "80", "VN-39": "75",
	"VN-40": "68", "VN-41": "80", "VN-43": "79", "VN-44": "91", "VN-45": "82",
	"VN-46": "82", "VN-47": "91", "VN-49": "86", "VN-50": "86", "VN-51": "86",
	"VN-52": "92", "VN-53": "19", "VN-54": "24", "VN-55": "96", "VN-56": "24",
	"VN-57": "79", "VN-58": "75", "VN-59": "96", "VN-61": "31", "VN-63": "37",
	"VN-66": "33", "VN-67": "37", "VN-68": "25", "VN-69": "19", "VN-70": "25",
	"VN-71": "11", "VN-72": "68", "VN-73": "92",
}

func hasDigits(value string) bool {
	for _, r := range value {
		if r >= '0' && r <= '9' {
			return true
		}
	}
	return false
}

// ReverseProvince normalizes pre-2025 province names and ISO 3166-2:VN subdivisions
// that external map/shipping providers return to the 34-province catalog used by checkout.
func ReverseProvince(candidates ...string) string {
	aliases := map[string]string{
		"hagiang": "8", "yenbai": "15", "backan": "19", "baccan": "19", "vinhphuc": "25", "hoabinh": "25",
		"bacgiang": "24", "haiduong": "31", "thaibinh": "33", "namdinh": "37", "hanam": "37",
		"quangbinh": "44", "thuathienhue": "46", "quangnam": "48", "kontum": "51", "binhdinh": "52",
		"ninhthuan": "56", "phuyen": "66", "daclac": "66", "daknong": "68", "dacnong": "68", "binhthuan": "68", "binhphuoc": "75",
		"binhduong": "79", "bariavungtau": "79", "longan": "80", "tiengiang": "82", "bentre": "86",
		"travinh": "86", "kiengiang": "91", "soctrang": "92", "haugiang": "92", "baclieu": "96",
	}
	for code, name := range provinceNames {
		aliases[common.ProvinceKey(name)] = code
	}
	for _, candidate := range candidates {
		if code := isoProvinceCodes[strings.ToUpper(strings.TrimSpace(candidate))]; code != "" {
			return code
		}
		// Real Vietnamese province names never contain digits; skip carrier test entries such as "Hà Nội 02".
		if hasDigits(candidate) {
			continue
		}
		if code := aliases[common.ProvinceKey(candidate)]; code != "" {
			return code
		}
	}
	return ""
}
