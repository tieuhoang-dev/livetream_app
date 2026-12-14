package shipping

import (
	"context"
	"errors"

	"livesteam_app/internal/models"
	carrier "livesteam_app/internal/platform/shipping"
)

type ShippingProvince struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	ProvinceCode string `json:"province_code"`
}

func supportsDirection(supportType int, pickup bool) bool {
	return supportType == 3 || (pickup && supportType == 1) || (!pickup && supportType == 2)
}

func resolveCarrierArea(ctx context.Context, provider carrier.Provider, provinceID, districtID int, expectedProvinceCode string, pickup bool) (carrier.Province, carrier.District, []carrier.Ward, error) {
	var province carrier.Province
	var district carrier.District
	if provinceID <= 0 || districtID <= 0 {
		return province, district, nil, errors.New("shipping_address_required")
	}
	provinces, err := provider.Provinces(ctx)
	if err != nil {
		return province, district, nil, err
	}
	for _, row := range provinces {
		if row.ID == provinceID {
			code := ReverseProvince(row.Name)
			if code != "" && (expectedProvinceCode == "" || code == expectedProvinceCode) {
				province = row
			}
			break
		}
	}
	if province.ID == 0 {
		return province, district, nil, errors.New("shipping_address_unavailable")
	}
	districts, err := provider.Districts(ctx, provinceID)
	if err != nil {
		return province, district, nil, err
	}
	for _, row := range districts {
		if row.ID == districtID && supportsDirection(row.SupportType, pickup) {
			district = row
			break
		}
	}
	if district.ID == 0 {
		return province, district, nil, errors.New("shipping_address_unavailable")
	}
	wards, err := provider.Wards(ctx, districtID)
	return province, district, wards, err
}

func ShippingProvinces(ctx context.Context) ([]ShippingProvince, error) {
	provider, err := carrier.Default()
	if err != nil {
		return nil, err
	}
	rows, err := provider.Provinces(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]ShippingProvince, 0, len(rows))
	for _, row := range rows {
		if code := ReverseProvince(row.Name); code != "" {
			result = append(result, ShippingProvince{ID: row.ID, Name: row.Name, ProvinceCode: code})
		}
	}
	return result, nil
}

func CarrierRoute(ctx context.Context, provider carrier.Provider, address models.DeliveryAddress, pickup bool) (carrier.Route, error) {
	if address.CarrierProvinceID <= 0 || address.CarrierDistrictID <= 0 || address.CarrierWardCode == "" {
		return carrier.Route{}, errors.New("shipping_address_required")
	}
	_, _, wards, err := resolveCarrierArea(ctx, provider, address.CarrierProvinceID, address.CarrierDistrictID, address.ProvinceCode, pickup)
	if err != nil {
		return carrier.Route{}, err
	}
	for _, ward := range wards {
		if ward.Code == address.CarrierWardCode && supportsDirection(ward.SupportType, pickup) {
			return carrier.Route{DistrictID: address.CarrierDistrictID, WardCode: ward.Code, WardName: ward.Name}, nil
		}
	}
	return carrier.Route{}, errors.New("shipping_address_unavailable")
}
