package shipping

import (
	_ "embed"
	"encoding/json"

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

// ReverseProvince normalizes pre-2025 province names that some map providers
// still return to the 34-province catalog used by checkout; unknown areas need manual input.
func ReverseProvince(candidates ...string) string {
	aliases := map[string]string{
		"hagiang": "8", "yenbai": "15", "backan": "19", "vinhphuc": "25", "hoabinh": "25",
		"bacgiang": "24", "haiduong": "31", "thaibinh": "33", "namdinh": "37", "hanam": "37",
		"quangbinh": "44", "thuathienhue": "46", "quangnam": "48", "kontum": "51", "binhdinh": "52",
		"ninhthuan": "56", "phuyen": "66", "daknong": "68", "binhthuan": "68", "binhphuoc": "75",
		"binhduong": "79", "bariavungtau": "79", "longan": "80", "tiengiang": "82", "bentre": "86",
		"travinh": "86", "kiengiang": "91", "soctrang": "92", "haugiang": "92", "baclieu": "96",
	}
	for code, name := range provinceNames {
		aliases[common.ProvinceKey(name)] = code
	}
	for _, candidate := range candidates {
		if code := aliases[common.ProvinceKey(candidate)]; code != "" {
			return code
		}
	}
	return ""
}
