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
	"strconv"
	"strings"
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
	address := geocodedLocation{
		DeliveryAddress: models.DeliveryAddress{
			LocationMode: "current",
			ProvinceCode: code,
			ProvinceName: ProvinceName(code),
			Ward:         common.LimitedAddress(common.FirstAddressPart(a["quarter"], a["suburb"], a["village"], a["town"]), 100),
			AddressLine:  common.LimitedAddress(street, 255),
			Latitude:     &latitude,
			Longitude:    &longitude,
		},
		provinceHints: []string{a["state"], a["province"], a["city"], a["region"]},
		districtHints: []string{a["city_district"], a["county"], a["state_district"]},
	}
	if len(g.cache) >= 256 {
		clear(g.cache)
	}
	g.cache[key] = cachedLocation{address: address, expires: time.Now().Add(10 * time.Minute)}
	return address, nil
}

func matchGeocodedArea(ctx context.Context, location geocodedLocation) models.DeliveryAddress {
	address := location.DeliveryAddress
	if common.FirstAddressPart(location.districtHints...) == "" {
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
	var exact, aliases []int
	for _, province := range provinces {
		if ReverseProvince(province.Name) != address.ProvinceCode {
			continue
		}
		aliases = append(aliases, province.ID)
		for _, hint := range location.provinceHints {
			if hint != "" && common.ProvinceKeyStrict(hint) == common.ProvinceKeyStrict(province.Name) {
				exact = append(exact, province.ID)
				break
			}
		}
	}
	if len(exact) == 0 {
		exact = aliases
	}
	if len(exact) != 1 {
		return address
	}
	districts, err := provider.Districts(ctx, exact[0])
	if err != nil {
		return address
	}
	var matches []int
	for _, district := range districts {
		if district.SupportType < 1 || district.SupportType > 3 {
			continue
		}
		for _, hint := range location.districtHints {
			if hint != "" && common.AreaKey(hint) == common.AreaKey(district.Name) {
				matches = append(matches, district.ID)
				break
			}
		}
	}
	if len(matches) != 1 {
		return address
	}
	address.CarrierProvinceID, address.CarrierDistrictID = exact[0], matches[0]
	wards, err := provider.Wards(ctx, matches[0])
	if err != nil {
		return address
	}
	var codes []string
	for _, ward := range wards {
		if ward.SupportType >= 1 && ward.SupportType <= 3 && address.Ward != "" && common.AreaKey(ward.Name) == common.AreaKey(address.Ward) {
			codes = append(codes, ward.Code)
		}
	}
	if len(codes) == 1 {
		address.CarrierWardCode = codes[0]
	}
	return address
}
