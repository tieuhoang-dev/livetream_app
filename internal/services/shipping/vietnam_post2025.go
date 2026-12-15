package shipping

import (
	"strings"
	"unicode"

	"livesteam_app/internal/services/common"
)

// post2025WardRoute maps newly coined post-July-2025 merged ward names (which do
// not match any pre-2025 ward or district name verbatim) to the corresponding
// GHN pre-2025 province, district, and seat ward keys.
type post2025WardRoute struct {
	ghnProvinceKey string
	districtKey    string
	seatWardKey    string
}

var post2025UrbanWards = map[string]map[string]post2025WardRoute{
	// Hà Nội
	"1": {
		"hongha": {ghnProvinceKey: "hanoi", districtKey: "hoankiem", seatWardKey: "phuctan"},
		"tuliem": {ghnProvinceKey: "hanoi", districtKey: "namtuliem", seatWardKey: "mydinh1"},
	},
	// Thành phố Huế
	"46": {
		"thuanhoa": {ghnProvinceKey: "thuathienhue", districtKey: "hue", seatWardKey: "vinhninh"},
		"phuxuan":  {ghnProvinceKey: "thuathienhue", districtKey: "hue", seatWardKey: "phuhau"},
	},
	// Lâm Đồng (Đà Lạt merged wards)
	"68": {
		"xuanhuongdalat":  {ghnProvinceKey: "lamdong", districtKey: "dalat", seatWardKey: "1"},
		"camlydalat":      {ghnProvinceKey: "lamdong", districtKey: "dalat", seatWardKey: "5"},
		"lamviendalat":    {ghnProvinceKey: "lamdong", districtKey: "dalat", seatWardKey: "8"},
		"xuantruongdalat": {ghnProvinceKey: "lamdong", districtKey: "dalat", seatWardKey: "11"},
		"langbiangdalat":  {ghnProvinceKey: "lamdong", districtKey: "dalat", seatWardKey: "7"},
	},
	// Thành phố Hồ Chí Minh (numbered districts & TP. Thủ Đức merged wards)
	"79": {
		// Quận 1
		"saigon": {ghnProvinceKey: "hochiminh", districtKey: "1", seatWardKey: "bennghe"},
		// Quận 3
		"xuanhoa":  {ghnProvinceKey: "hochiminh", districtKey: "3", seatWardKey: "vothisau"},
		"nhieuloc": {ghnProvinceKey: "hochiminh", districtKey: "3", seatWardKey: "9"},
		"banco":    {ghnProvinceKey: "hochiminh", districtKey: "3", seatWardKey: "3"},
		// Quận 4
		"xomchieu": {ghnProvinceKey: "hochiminh", districtKey: "4", seatWardKey: "13"},
		"khanhhoi": {ghnProvinceKey: "hochiminh", districtKey: "4", seatWardKey: "4"},
		"vinhhoi":  {ghnProvinceKey: "hochiminh", districtKey: "4", seatWardKey: "1"},
		// Quận 5
		"choquan": {ghnProvinceKey: "hochiminh", districtKey: "5", seatWardKey: "1"},
		"andong":  {ghnProvinceKey: "hochiminh", districtKey: "5", seatWardKey: "9"},
		"cholon":  {ghnProvinceKey: "hochiminh", districtKey: "5", seatWardKey: "11"},
		// Quận 6
		"binhtien": {ghnProvinceKey: "hochiminh", districtKey: "6", seatWardKey: "1"},
		"binhtay":  {ghnProvinceKey: "hochiminh", districtKey: "6", seatWardKey: "2"},
		"binhphu":  {ghnProvinceKey: "hochiminh", districtKey: "6", seatWardKey: "10"},
		"phulam":   {ghnProvinceKey: "hochiminh", districtKey: "6", seatWardKey: "13"},
		// Quận 7
		"tanmy":    {ghnProvinceKey: "hochiminh", districtKey: "7", seatWardKey: "tanphu"},
		"tanthuan": {ghnProvinceKey: "hochiminh", districtKey: "7", seatWardKey: "tanthuandong"},
		// Quận 8
		"chanhhung": {ghnProvinceKey: "hochiminh", districtKey: "8", seatWardKey: "4"},
		"binhdong":  {ghnProvinceKey: "hochiminh", districtKey: "8", seatWardKey: "6"},
		"phudinh":   {ghnProvinceKey: "hochiminh", districtKey: "8", seatWardKey: "16"},
		// Quận 10
		"dienhong": {ghnProvinceKey: "hochiminh", districtKey: "10", seatWardKey: "14"},
		"vuonlai":  {ghnProvinceKey: "hochiminh", districtKey: "10", seatWardKey: "1"},
		"hoahung":  {ghnProvinceKey: "hochiminh", districtKey: "10", seatWardKey: "12"},
		// Quận 11
		"minhphung": {ghnProvinceKey: "hochiminh", districtKey: "11", seatWardKey: "1"},
		"binhthoi":  {ghnProvinceKey: "hochiminh", districtKey: "11", seatWardKey: "3"},
		"hoabinh":   {ghnProvinceKey: "hochiminh", districtKey: "11", seatWardKey: "5"},
		"phutho":    {ghnProvinceKey: "hochiminh", districtKey: "11", seatWardKey: "11"},
		// TP. Thủ Đức merged names whose base lacks A/B/Đông/Tây/Chánh suffix in GHN
		"hiepbinh":    {ghnProvinceKey: "hochiminh", districtKey: "thuduc", seatWardKey: "hiepbinhchanh"},
		"binhtrung":   {ghnProvinceKey: "hochiminh", districtKey: "thuduc", seatWardKey: "binhtrungdong"},
		"tangnhonphu": {ghnProvinceKey: "hochiminh", districtKey: "thuduc", seatWardKey: "tangnhonphua"},
		"phuoclong":   {ghnProvinceKey: "hochiminh", districtKey: "thuduc", seatWardKey: "phuoclongb"},
	},
}

// postcode2GHNProvince maps 5-digit Vietnam postal code 2-digit prefixes
// (Decision 2475/QĐ-BTTTT) to pre-2025 GHN province keys for merged provinces,
// used strictly as a soft preference / tie-breaker when disambiguating.
var postcode2GHNProvince = map[string]string{
	"10": "hanoi", "11": "hanoi", "12": "hanoi", "13": "hanoi", "14": "hanoi", "15": "hanoi",
	"17": "haiduong", "18": "haiphong",
	"50": "danang", "51": "quangnam", "52": "quangnam",
	"70": "hochiminh", "71": "hochiminh", "72": "hochiminh", "73": "hochiminh", "74": "hochiminh",
	"75": "binhduong",
	"78": "bariavungtau", "79": "bariavungtau",
}

// postcode3GHNDistrict maps verified 3-digit urban postal prefixes to GHN district keys.
var postcode3GHNDistrict = map[string]string{
	// Hà Nội
	"100": "hoankiem", "110": "hoankiem",
	"111": "badinh",
	"112": "tayho",
	"113": "caugiay",
	"114": "thanhxuan",
	"115": "dongda",
	"116": "haibatrung",
	"117": "hoangmai",
	"118": "longbien",
	"119": "bactuliem",
	"120": "namtuliem",
	"121": "hadong",
	// Đà Nẵng
	"502": "haichau",
	"503": "thanhkhe",
	"504": "sontra",
	"505": "nguhanhson",
	"506": "lienchieu",
	"507": "camle",
	"508": "hoavang",
	// TP. Hồ Chí Minh & Bình Dương
	"710": "1",
	"711": "thuduc", "712": "thuduc", "713": "thuduc",
	"750": "thudaumot", "751": "thudaumot",
	"752": "thuanan",
	"753": "dian",
}

func cleanVietnamPostcode(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) != 5 {
		return ""
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return raw
}

func asciiAlphaFold(value string) string {
	// ProvinceKey without prefix/suffix stripping is non-exported; AreaKey keeps digits.
	// Using Lower + AreaKey/word inspection on tokens gives reliable prefix checks.
	return strings.ToLower(strings.TrimSpace(value))
}

func hasExplicitWardPrefix(value string) bool {
	s := asciiAlphaFold(value)
	for _, prefix := range []string{"phường ", "phuong ", "p.", "p ", "xã ", "xa ", "thị trấn ", "thi tran ", "tt.", "đặc khu ", "dac khu ", "ward "} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func hasSubWardPrefix(value string) bool {
	s := asciiAlphaFold(value)
	for _, prefix := range []string{"tổ dân phố", "to dan pho", "khu phố", "khu pho", "thôn ", "thon ", "ấp ", "ap ", "bản ", "ban ", "xóm ", "xom ", "tổ ", "to ", "cụm ", "cum "} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// extractSubWardCore turns e.g. "Tổ dân phố Hàng Trống 1" into "Hàng Trống",
// while returning "" for purely numeric hamlet labels such as "Tổ dân phố 5".
func extractSubWardCore(value string) string {
	s := strings.TrimSpace(value)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	for _, prefix := range []string{"tổ dân phố", "to dan pho", "khu phố", "khu pho", "thôn", "thon", "ấp", "ap", "bản", "ban", "xóm", "xom", "tổ", "to"} {
		if strings.HasPrefix(low, prefix) {
			rest := strings.TrimSpace(low[len(prefix):])
			// Strip leading/trailing numbers (e.g. "32 Hải Châu" or "Hàng Trống 1").
			fields := strings.Fields(rest)
			for len(fields) > 0 && isNumberToken(fields[0]) {
				fields = fields[1:]
			}
			for len(fields) > 0 && isNumberToken(fields[len(fields)-1]) {
				fields = fields[:len(fields)-1]
			}
			core := strings.Join(fields, " ")
			if hasLetter(core) {
				return core
			}
			return ""
		}
	}
	return ""
}

func isNumberToken(tok string) bool {
	tok = strings.Trim(tok, ".,-#")
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func hasLetter(value string) bool {
	for _, r := range value {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

func isAllDigitsKey(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// selectGeocodedWard picks the true administrative ward/commune (Phường/Xã/Thị trấn)
// instead of a sub-ward neighborhood ("Đông B", "Tổ dân phố 32 Hải Châu") when OSM
// populates quarter/suburb/city_district differently across provinces.
func selectGeocodedWard(a map[string]string) string {
	wardFields := []string{a["suburb"], a["city_district"], a["quarter"], a["town"], a["village"], a["municipality"], a["county"]}
	for _, v := range wardFields {
		v = strings.TrimSpace(v)
		if v != "" && hasExplicitWardPrefix(v) && !hasSubWardPrefix(v) {
			return v
		}
	}
	for _, v := range []string{a["suburb"], a["quarter"], a["village"], a["town"], a["city_district"]} {
		v = strings.TrimSpace(v)
		if v != "" && !hasSubWardPrefix(v) {
			return v
		}
	}
	return common.FirstAddressPart(a["suburb"], a["quarter"], a["village"], a["town"], a["city_district"], a["neighbourhood"])
}

func collectGeocodedHints(a map[string]string, selectedWard string) (districtHints, wardHints, subWardHints []string) {
	seenDist, seenWard, seenSub := map[string]bool{}, map[string]bool{}, map[string]bool{}
	addWard := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || hasSubWardPrefix(v) {
			return
		}
		k := common.AreaKey(v)
		if k != "" && !seenWard[k] {
			seenWard[k] = true
			wardHints = append(wardHints, v)
		}
	}
	addSub := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if core := extractSubWardCore(v); core != "" {
			k := common.AreaKey(core)
			if k != "" && !seenSub[k] {
				seenSub[k] = true
				subWardHints = append(subWardHints, core)
			}
			return
		}
		if !hasExplicitWardPrefix(v) {
			k := common.AreaKey(v)
			if k != "" && !seenSub[k] {
				seenSub[k] = true
				subWardHints = append(subWardHints, v)
			}
		}
	}

	addWard(selectedWard)
	for _, raw := range []string{a["city_district"], a["county"], a["state_district"]} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		// Post-2025 OSM sometimes puts "Phường Hải Châu" in city_district.
		if hasExplicitWardPrefix(raw) {
			addWard(raw)
			continue
		}
		k := common.AreaKey(raw)
		if k != "" && !seenDist[k] {
			seenDist[k] = true
			districtHints = append(districtHints, raw)
		}
	}
	for _, raw := range []string{a["suburb"], a["quarter"], a["village"], a["town"]} {
		addWard(raw)
	}
	for _, raw := range []string{a["neighbourhood"], a["quarter"], a["suburb"], a["hamlet"]} {
		addSub(raw)
	}
	return districtHints, wardHints, subWardHints
}
