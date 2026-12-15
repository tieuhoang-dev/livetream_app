package shipping

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"livesteam_app/internal/models"
	carrier "livesteam_app/internal/platform/shipping"
	"livesteam_app/internal/services/common"
)

type cachedLocation struct {
	address geocodedLocation
	expires time.Time
}

type geocodedLocation struct {
	models.DeliveryAddress
	provinceHints []string
	districtHints []string
	wardHints     []string
	subWardHints  []string
	postcode      string
}

type reverseGeocoder struct {
	client   *http.Client
	endpoint string
	gate     chan struct{}
	next     time.Time
	cache    map[string]cachedLocation
}

var locationGeocoder = &reverseGeocoder{
	client: &http.Client{Timeout: 8 * time.Second},
	gate:   make(chan struct{}, 1),
	cache:  make(map[string]cachedLocation),
}

func ReverseGeocode(ctx context.Context, latitude, longitude float64) (models.DeliveryAddress, error) {
	location, err := locationGeocoder.lookup(ctx, latitude, longitude)
	if err != nil {
		return models.DeliveryAddress{}, err
	}
	return matchGeocodedArea(ctx, location), nil
}

func (g *reverseGeocoder) lookup(ctx context.Context, latitude, longitude float64) (geocodedLocation, error) {
	if !common.ValidCoordinates(latitude, longitude) {
		return geocodedLocation{}, errors.New("invalid_coordinates")
	}
	select {
	case g.gate <- struct{}{}:
		defer func() { <-g.gate }()
	case <-ctx.Done():
		return geocodedLocation{}, ctx.Err()
	}
	key := fmt.Sprintf("%.6f,%.6f", latitude, longitude)
	if item, ok := g.cache[key]; ok && time.Now().Before(item.expires) {
		result := item.address
		result.Latitude, result.Longitude = &latitude, &longitude
		return result, nil
	}
	if delay := time.Until(g.next); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return geocodedLocation{}, ctx.Err()
		}
	}
	endpoint := strings.TrimSpace(g.endpoint)
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("GEOCODING_REVERSE_URL"))
	}
	if endpoint == "" {
		endpoint = "https://nominatim.openstreetmap.org/reverse"
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return geocodedLocation{}, errors.New("geocoding_unavailable")
	}
	query := u.Query()
	query.Set("format", "jsonv2")
	query.Set("lat", strconv.FormatFloat(latitude, 'f', 6, 64))
	query.Set("lon", strconv.FormatFloat(longitude, 'f', 6, 64))
	query.Set("addressdetails", "1")
	query.Set("accept-language", "vi")
	query.Set("zoom", "18")
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return geocodedLocation{}, errors.New("geocoding_unavailable")
	}
	req.Header.Set("User-Agent", "LiveMart/1.0 (+https://github.com/tieuhoang-dev/livestream_app)")
	req.Header.Set("Accept", "application/json")
	g.next = time.Now().Add(time.Second)
	response, err := g.client.Do(req)
	if err != nil {
		return geocodedLocation{}, errors.New("geocoding_unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return geocodedLocation{}, errors.New("geocoding_unavailable")
	}
	var result struct {
		DisplayName string            `json:"display_name"`
		Address     map[string]string `json:"address"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 256<<10)).Decode(&result); err != nil {
		return geocodedLocation{}, errors.New("geocoding_unavailable")
	}
	a := result.Address
	code := ReverseProvince(a["state"], a["province"], a["city"], a["municipality"], a["region"], a["ISO3166-2-lvl4"])
	if strings.ToLower(a["country_code"]) != "vn" || code == "" {
		return geocodedLocation{}, errors.New("location_not_supported")
	}
	street := strings.TrimSpace(a["house_number"] + " " + common.FirstAddressPart(a["road"], a["pedestrian"], a["residential"]))
	if street == "" {
		street = result.DisplayName
	}
	selectedWard := selectGeocodedWard(a)
	districtHints, wardHints, subWardHints := collectGeocodedHints(a, selectedWard)
	address := geocodedLocation{
		DeliveryAddress: models.DeliveryAddress{
			LocationMode: "current",
			ProvinceCode: code,
			ProvinceName: ProvinceName(code),
			Ward:         common.LimitedAddress(selectedWard, 100),
			AddressLine:  common.LimitedAddress(street, 255),
			Latitude:     &latitude,
			Longitude:    &longitude,
		},
		provinceHints: []string{a["state"], a["province"], a["city"], a["municipality"], a["region"]},
		districtHints: districtHints,
		wardHints:     wardHints,
		subWardHints:  subWardHints,
		postcode:      cleanVietnamPostcode(a["postcode"]),
	}
	if len(g.cache) >= 256 {
		clear(g.cache)
	}
	g.cache[key] = cachedLocation{address: address, expires: time.Now().Add(10 * time.Minute)}
	return address, nil
}

type carrierProvinceDistricts struct {
	province  carrier.Province
	districts []carrier.District
}

type carrierDistrictWards struct {
	province carrier.Province
	district carrier.District
	wards    []carrier.Ward
}

type carrierWardMatch struct {
	province carrier.Province
	district carrier.District
	ward     carrier.Ward
}

func activeDistricts(rows []carrier.District) []carrier.District {
	out := make([]carrier.District, 0, len(rows))
	for _, d := range rows {
		if d.SupportType >= 1 && d.SupportType <= 3 {
			out = append(out, d)
		}
	}
	return out
}

// filterSupersededDistricts removes legacy pre-2021 districts (Quận 2, Quận 9,
// Quận Thủ Đức) when the unified "Thành Phố Thủ Đức" district is also active in
// the same GHN province, avoiding duplicate ward matches in districtless mode.
func filterSupersededDistricts(rows []carrier.District) []carrier.District {
	hasThuDucCity := false
	hasCityPrefix := map[string]bool{}
	for _, d := range rows {
		low := strings.ToLower(strings.TrimSpace(d.Name))
		if strings.HasPrefix(low, "thành phố ") || strings.HasPrefix(low, "tp ") || strings.HasPrefix(low, "tp.") {
			ak := common.AreaKey(d.Name)
			hasCityPrefix[ak] = true
			if ak == "thuduc" {
				hasThuDucCity = true
			}
		}
	}
	if !hasThuDucCity && len(hasCityPrefix) == 0 {
		return rows
	}
	out := make([]carrier.District, 0, len(rows))
	for _, d := range rows {
		low := strings.ToLower(strings.TrimSpace(d.Name))
		ak := common.AreaKey(d.Name)
		isQuan := strings.HasPrefix(low, "quận ") || strings.HasPrefix(low, "quan ")
		if isQuan && hasCityPrefix[ak] {
			continue
		}
		if hasThuDucCity && isQuan && (ak == "2" || ak == "9") {
			continue
		}
		out = append(out, d)
	}
	return out
}

func loadDistrictWardsConcurrent(ctx context.Context, provider carrier.Provider, groups []carrierProvinceDistricts) []carrierDistrictWards {
	var targets []carrierDistrictWards
	for _, g := range groups {
		for _, d := range filterSupersededDistricts(g.districts) {
			targets = append(targets, carrierDistrictWards{province: g.province, district: d})
		}
	}
	if len(targets) == 0 {
		return nil
	}
	const workers = 8
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i := range targets {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			wards, err := provider.Wards(ctx, targets[idx].district.ID)
			if err == nil {
				targets[idx].wards = wards
			}
		}(i)
	}
	wg.Wait()
	return targets
}

func matchWardInDistrict(wards []carrier.Ward, wardHints, subWardHints []string, preferredWardKey string, allowRepresentativeFallback bool) string {
	var supported []carrier.Ward
	for _, w := range wards {
		if w.SupportType >= 1 && w.SupportType <= 3 && w.Code != "" {
			supported = append(supported, w)
		}
	}
	if len(supported) == 0 {
		return ""
	}
	// 1. Exact wardHints match.
	for _, hint := range wardHints {
		hk := common.AreaKey(hint)
		if hk == "" {
			continue
		}
		var codes []string
		for _, w := range supported {
			if common.AreaKey(w.Name) == hk {
				codes = append(codes, w.Code)
			}
		}
		if len(codes) == 1 {
			return codes[0]
		}
		if len(codes) > 1 {
			return ""
		}
	}
	// 2. Sub-ward / neighbourhood match (e.g. "Tổ dân phố Hàng Trống 1" -> "Phường Hàng Trống").
	for _, hint := range subWardHints {
		hk := common.AreaKey(hint)
		if hk == "" || isAllDigitsKey(hk) {
			continue
		}
		var codes []string
		for _, w := range supported {
			if common.AreaKey(w.Name) == hk {
				codes = append(codes, w.Code)
			}
		}
		if len(codes) == 1 {
			return codes[0]
		}
	}
	// 3. Explicit seat/preferred ward key (e.g. Phường Sài Gòn -> Phường Bến Nghé) or numbered I / 1 base ward (e.g. Phường Hải Châu -> Phường Hải Châu I).
	candidates := []string{}
	if preferredWardKey != "" {
		candidates = append(candidates, preferredWardKey, preferredWardKey+"i", preferredWardKey+"1")
	}
	for _, hint := range wardHints {
		if hk := common.AreaKey(hint); hk != "" && !isAllDigitsKey(hk) {
			candidates = append(candidates, hk+"i", hk+"1")
		}
	}
	for _, ck := range candidates {
		var codes []string
		for _, w := range supported {
			if common.AreaKey(w.Name) == ck {
				codes = append(codes, w.Code)
			}
		}
		if len(codes) == 1 {
			return codes[0]
		}
	}
	// 4. For post-2025 districtless wards where the district is uniquely confirmed
	// but GHN still lists only pre-2025 sub-wards (e.g. Phường Cầu Giấy -> Quận Cầu Giấy),
	// pick a deterministic full-service (SupportType==3) ward in that district so quotes work immediately.
	if !allowRepresentativeFallback {
		return ""
	}
	var fullService []carrier.Ward
	for _, w := range supported {
		if w.SupportType == 3 {
			fullService = append(fullService, w)
		}
	}
	if len(fullService) == 0 {
		fullService = supported
	}
	sort.Slice(fullService, func(i, j int) bool { return fullService[i].Code < fullService[j].Code })
	return fullService[0].Code
}

func matchGeocodedArea(ctx context.Context, location geocodedLocation) models.DeliveryAddress {
	address := location.DeliveryAddress
	wardHints := location.wardHints
	if len(wardHints) == 0 && strings.TrimSpace(address.Ward) != "" {
		wardHints = []string{address.Ward}
	}
	if common.FirstAddressPart(location.districtHints...) == "" && len(wardHints) == 0 && location.postcode == "" {
		return address
	}
	provider, err := carrier.Default()
	if err != nil {
		return address
	}
	provinces, err := provider.Provinces(ctx)
	if err != nil {
		return address
	}

	var candidates, exactProvinces []carrierProvinceDistricts
	for _, province := range provinces {
		if ReverseProvince(province.Name) != address.ProvinceCode {
			continue
		}
		districts, err := provider.Districts(ctx, province.ID)
		if err != nil {
			continue
		}
		active := activeDistricts(districts)
		if len(active) == 0 {
			continue
		}
		entry := carrierProvinceDistricts{province: province, districts: active}
		candidates = append(candidates, entry)
		for _, hint := range location.provinceHints {
			if hint != "" && common.ProvinceKeyStrict(hint) == common.ProvinceKeyStrict(province.Name) {
				exactProvinces = append(exactProvinces, entry)
				break
			}
		}
	}
	if len(candidates) == 0 {
		return address
	}

	// Path 1: Explicit district hints provided (legacy / pre-2025 geocoder).
	if common.FirstAddressPart(location.districtHints...) != "" {
		scope := exactProvinces
		if len(scope) == 0 {
			scope = candidates
		}
		type distPair struct {
			prov carrier.Province
			dist carrier.District
		}
		var matches []distPair
		for _, g := range scope {
			for _, district := range g.districts {
				for _, hint := range location.districtHints {
					if hint != "" && common.AreaKey(hint) == common.AreaKey(district.Name) {
						matches = append(matches, distPair{prov: g.province, dist: district})
						break
					}
				}
			}
		}
		if len(matches) != 1 {
			return address
		}
		address.CarrierProvinceID, address.CarrierDistrictID = matches[0].prov.ID, matches[0].dist.ID
		wards, err := provider.Wards(ctx, matches[0].dist.ID)
		if err != nil {
			return address
		}
		address.CarrierWardCode = matchWardInDistrict(wards, wardHints, location.subWardHints, "", false)
		return address
	}

	// Path 2: Post-2025 2-tier Vietnam address (Nominatim omits Quận/Huyện).
	// 2a. Check newly coined post-2025 urban ward aliases first (only 1 Wards call needed).
	if routesByWard := post2025UrbanWards[address.ProvinceCode]; len(routesByWard) > 0 {
		for _, wh := range wardHints {
			route, ok := routesByWard[common.AreaKey(wh)]
			if !ok {
				continue
			}
			var matched []carrierDistrictWards
			for _, g := range candidates {
				if route.ghnProvinceKey != "" && common.ProvinceKey(g.province.Name) != route.ghnProvinceKey {
					continue
				}
				for _, d := range filterSupersededDistricts(g.districts) {
					if common.AreaKey(d.Name) == route.districtKey {
						matched = append(matched, carrierDistrictWards{province: g.province, district: d})
					}
				}
			}
			if len(matched) == 1 {
				address.CarrierProvinceID, address.CarrierDistrictID = matched[0].province.ID, matched[0].district.ID
				if wards, err := provider.Wards(ctx, matched[0].district.ID); err == nil {
					address.CarrierWardCode = matchWardInDistrict(wards, wardHints, location.subWardHints, route.seatWardKey, true)
				}
				return address
			}
		}
	}

	// 2b. Scope by 2-digit postcode preference first when multiple pre-2025 GHN provinces merged into one 34-province code.
	preferredProvKey := ""
	if len(location.postcode) == 5 {
		preferredProvKey = postcode2GHNProvince[location.postcode[:2]]
	}
	preferredDistKey := ""
	if len(location.postcode) == 5 {
		preferredDistKey = postcode3GHNDistrict[location.postcode[:3]]
	}

	var primaryGroups, fallbackGroups []carrierProvinceDistricts
	if preferredProvKey != "" && len(candidates) > 1 {
		for _, g := range candidates {
			if common.ProvinceKey(g.province.Name) == preferredProvKey {
				primaryGroups = append(primaryGroups, g)
			} else {
				fallbackGroups = append(fallbackGroups, g)
			}
		}
	}
	if len(primaryGroups) == 0 {
		primaryGroups = candidates
		fallbackGroups = nil
	}

	catalog := loadDistrictWardsConcurrent(ctx, provider, primaryGroups)
	resolved, ok := resolveFromDistrictCatalog(address, catalog, wardHints, location.subWardHints, preferredDistKey)
	if ok {
		return resolved
	}
	if len(fallbackGroups) > 0 {
		more := loadDistrictWardsConcurrent(ctx, provider, fallbackGroups)
		allCatalog := append(catalog, more...)
		if resolved, ok := resolveFromDistrictCatalog(address, allCatalog, wardHints, location.subWardHints, preferredDistKey); ok {
			return resolved
		}
	}
	if len(candidates) == 1 {
		address.CarrierProvinceID = candidates[0].province.ID
	} else if len(primaryGroups) == 1 && preferredProvKey != "" {
		address.CarrierProvinceID = primaryGroups[0].province.ID
	}
	return address
}

func resolveFromDistrictCatalog(address models.DeliveryAddress, catalog []carrierDistrictWards, wardHints, subWardHints []string, preferredDistKey string) (models.DeliveryAddress, bool) {
	// Tier A: Direct unique ward name match across districts.
	hadAmbiguousWard := false
	for _, wh := range wardHints {
		wk := common.AreaKey(wh)
		if wk == "" {
			continue
		}
		var matches []carrierWardMatch
		for _, entry := range catalog {
			for _, w := range entry.wards {
				if w.SupportType >= 1 && w.SupportType <= 3 && w.Code != "" && common.AreaKey(w.Name) == wk {
					matches = append(matches, carrierWardMatch{province: entry.province, district: entry.district, ward: w})
				}
			}
		}
		if len(matches) > 1 && preferredDistKey != "" {
			var narrowed []carrierWardMatch
			for _, m := range matches {
				if common.AreaKey(m.district.Name) == preferredDistKey {
					narrowed = append(narrowed, m)
				}
			}
			if len(narrowed) > 0 {
				matches = narrowed
			}
		}
		if len(matches) > 1 && !isAllDigitsKey(wk) {
			var eponymous []carrierWardMatch
			for _, m := range matches {
				if common.AreaKey(m.district.Name) == wk {
					eponymous = append(eponymous, m)
				}
			}
			if len(eponymous) == 1 {
				matches = eponymous
			}
		}
		if len(matches) == 1 {
			address.CarrierProvinceID = matches[0].province.ID
			address.CarrierDistrictID = matches[0].district.ID
			address.CarrierWardCode = matches[0].ward.Code
			return address, true
		}
		if len(matches) > 1 {
			hadAmbiguousWard = true
		}
	}

	// Tier B: Post-2025 ward named after its former district/city/town (e.g. Phường Hoàn Kiếm -> Quận Hoàn Kiếm, Phường Cầu Giấy -> Quận Cầu Giấy, Phường Hải Châu -> Quận Hải Châu).
	if !hadAmbiguousWard {
		for _, wh := range wardHints {
			wk := common.AreaKey(wh)
			if wk == "" || isAllDigitsKey(wk) {
				continue
			}
			var distMatches []carrierDistrictWards
			for _, entry := range catalog {
				if common.AreaKey(entry.district.Name) == wk {
					distMatches = append(distMatches, entry)
				}
			}
			if len(distMatches) == 1 {
				address.CarrierProvinceID = distMatches[0].province.ID
				address.CarrierDistrictID = distMatches[0].district.ID
				address.CarrierWardCode = matchWardInDistrict(distMatches[0].wards, wardHints, subWardHints, wk, true)
				return address, true
			}
		}
	}

	// Tier C: Verified 3-digit urban postcode district match.
	if preferredDistKey != "" {
		var distMatches []carrierDistrictWards
		for _, entry := range catalog {
			if common.AreaKey(entry.district.Name) == preferredDistKey {
				distMatches = append(distMatches, entry)
			}
		}
		if len(distMatches) == 1 {
			address.CarrierProvinceID = distMatches[0].province.ID
			address.CarrierDistrictID = distMatches[0].district.ID
			address.CarrierWardCode = matchWardInDistrict(distMatches[0].wards, wardHints, subWardHints, "", true)
			return address, true
		}
	}

	return address, false
}
