package shipping

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"

	"livesteam_app/internal/models"
	carrier "livesteam_app/internal/platform/shipping"
	"livesteam_app/internal/services/common"
)

type NearbyStation struct {
	ID             int                     `json:"id"`
	Name           string                  `json:"name"`
	Address        string                  `json:"address"`
	Latitude       *float64                `json:"latitude,omitempty"`
	Longitude      *float64                `json:"longitude,omitempty"`
	DistanceMeters *int                    `json:"distance_meters,omitempty"`
	PickupAddress  *models.DeliveryAddress `json:"pickup_address,omitempty"`
}

type NearbyStationResult struct {
	Selected    *NearbyStation  `json:"selected,omitempty"`
	Data        []NearbyStation `json:"data"`
	District    string          `json:"district"`
	Complete    bool            `json:"complete"`
	Environment string          `json:"environment"`
	QuoteOnly   bool            `json:"quote_only"`
}

func stationPickup(station carrier.Station, province carrier.Province, district carrier.District, wards []carrier.Ward) *models.DeliveryAddress {
	if station.ID <= 0 || strings.TrimSpace(station.Name) == "" || strings.TrimSpace(station.Address) == "" || station.DistrictName == "" || common.AreaKey(station.DistrictName) != common.AreaKey(district.Name) || common.ProvinceKey(station.ProvinceName) != common.ProvinceKey(province.Name) {
		return nil
	}
	var matches []carrier.Ward
	for _, row := range wards {
		if supportsDirection(row.SupportType, true) && common.AreaKey(row.Name) == common.AreaKey(station.WardName) {
			matches = append(matches, row)
		}
	}
	if len(matches) != 1 {
		return nil
	}
	code := ReverseProvince(province.Name)
	address := &models.DeliveryAddress{
		StationID:         station.ID,
		StationName:       common.LimitedAddress(station.Name, 255),
		LocationMode:      "manual",
		ProvinceCode:      code,
		ProvinceName:      ProvinceName(code),
		CarrierProvinceID: province.ID,
		CarrierDistrictID: district.ID,
		CarrierWardCode:   matches[0].Code,
		Ward:              matches[0].Name,
		AddressLine:       common.LimitedAddress(station.Address, 255),
	}
	if station.Latitude != nil && station.Longitude != nil && common.ValidCoordinates(*station.Latitude, *station.Longitude) {
		address.Latitude, address.Longitude = station.Latitude, station.Longitude
	}
	return address
}

func NearbyShippingStations(ctx context.Context, latitude, longitude float64, provinceID, districtID int) (NearbyStationResult, error) {
	result := NearbyStationResult{Data: make([]NearbyStation, 0), QuoteOnly: true}
	if !common.ValidCoordinates(latitude, longitude) {
		return result, errors.New("invalid_coordinates")
	}
	provider, err := carrier.Default()
	if err != nil {
		return result, err
	}
	province, district, wards, err := resolveCarrierArea(ctx, provider, provinceID, districtID, "", true)
	if err != nil {
		return result, err
	}
	stations, err := provider.Stations(ctx, districtID)
	if err != nil {
		return result, err
	}
	result.District, result.Complete, result.Environment = district.Name, stations.Complete, provider.Environment()
	for _, row := range stations.Data {
		if row.ID <= 0 || strings.TrimSpace(row.Name) == "" {
			continue
		}
		item := NearbyStation{
			ID:            row.ID,
			Name:          common.LimitedAddress(row.Name, 255),
			Address:       common.LimitedAddress(row.Address, 500),
			PickupAddress: stationPickup(row, province, district, wards),
		}
		if row.Latitude != nil && row.Longitude != nil && common.ValidCoordinates(*row.Latitude, *row.Longitude) {
			distance := int(math.Round(common.DistanceMeters(latitude, longitude, *row.Latitude, *row.Longitude)))
			item.Latitude, item.Longitude, item.DistanceMeters = row.Latitude, row.Longitude, &distance
		}
		result.Data = append(result.Data, item)
	}
	sort.SliceStable(result.Data, func(i, j int) bool {
		a, b := result.Data[i].DistanceMeters, result.Data[j].DistanceMeters
		if a == nil {
			return false
		}
		if b == nil {
			return true
		}
		return *a < *b
	})
	for i := range result.Data {
		if result.Data[i].DistanceMeters != nil && result.Data[i].PickupAddress != nil {
			result.Selected = &result.Data[i]
			break
		}
	}
	return result, nil
}

func ResolveStationPickup(ctx context.Context, provider carrier.Provider, input models.DeliveryAddress) (models.DeliveryAddress, error) {
	province, district, wards, err := resolveCarrierArea(ctx, provider, input.CarrierProvinceID, input.CarrierDistrictID, "", true)
	if err != nil {
		return input, err
	}
	stations, err := provider.Stations(ctx, district.ID)
	if err != nil {
		return input, err
	}
	for _, station := range stations.Data {
		if station.ID != input.StationID {
			continue
		}
		address := stationPickup(station, province, district, wards)
		if address == nil {
			break
		}
		address.Name, address.Phone = input.Name, input.Phone
		return *address, nil
	}
	return input, errors.New("shipping_station_invalid")
}

func NormalizePickup(ctx context.Context, input models.DeliveryAddress) (models.DeliveryAddress, error) {
	if input.UseNearestStation {
		if input.Latitude == nil || input.Longitude == nil {
			return input, errors.New("invalid_coordinates")
		}
		nearby, err := NearbyShippingStations(ctx, *input.Latitude, *input.Longitude, input.CarrierProvinceID, input.CarrierDistrictID)
		if err != nil {
			return input, err
		}
		if nearby.Selected == nil {
			return input, errors.New("shipping_station_unavailable")
		}
		chosen := *nearby.Selected.PickupAddress
		chosen.Name, chosen.Phone = input.Name, input.Phone
		return NormalizeDelivery(chosen)
	}
	if input.StationID < 0 {
		return input, errors.New("shipping_station_invalid")
	}
	if input.StationID > 0 {
		provider, err := carrier.Default()
		if err != nil {
			return input, err
		}
		input, err = ResolveStationPickup(ctx, provider, input)
		if err != nil {
			return input, err
		}
	} else {
		input.StationName = ""
	}
	return NormalizeDelivery(input)
}
