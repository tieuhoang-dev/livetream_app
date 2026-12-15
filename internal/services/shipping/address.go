package shipping

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/services/common"
)

var deliveryPhone = regexp.MustCompile(`^(0[0-9]{9,10}|\+84[0-9]{9,10})$`)

func NormalizeDeliveryArea(input models.DeliveryAddress) (models.DeliveryAddress, error) {
	input.CarrierWardCode = strings.TrimSpace(input.CarrierWardCode)
	if input.CarrierProvinceID < 0 || input.CarrierDistrictID < 0 || len(input.CarrierWardCode) > 32 {
		return input, errors.New("shipping_address_required")
	}
	if input.LocationMode != "" && input.LocationMode != "manual" && input.LocationMode != "current" {
		return input, errors.New("invalid_delivery_address")
	}
	if input.LocationMode == "current" && (input.Latitude == nil || input.Longitude == nil) {
		return input, errors.New("invalid_delivery_address")
	}
	code, err := strconv.Atoi(strings.TrimSpace(input.ProvinceCode))
	if err == nil {
		input.ProvinceCode = strconv.Itoa(code)
	}
	input.ProvinceName = ProvinceName(input.ProvinceCode)
	if input.ProvinceName == "" {
		return input, errors.New("invalid_delivery_address")
	}
	if (input.Latitude == nil) != (input.Longitude == nil) {
		return input, errors.New("invalid_delivery_address")
	}
	if input.Latitude != nil && !common.ValidCoordinates(*input.Latitude, *input.Longitude) {
		return input, errors.New("invalid_delivery_address")
	}
	return input, nil
}

func NormalizeDelivery(input models.DeliveryAddress) (models.DeliveryAddress, error) {
	input, err := NormalizeDeliveryArea(input)
	if err != nil {
		return input, err
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Phone = strings.NewReplacer(" ", "", "-", "", ".", "").Replace(strings.TrimSpace(input.Phone))
	input.Ward = strings.TrimSpace(input.Ward)
	input.AddressLine = strings.TrimSpace(input.AddressLine)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 100 || !deliveryPhone.MatchString(input.Phone) || input.Ward == "" || utf8.RuneCountInString(input.Ward) > 100 || input.AddressLine == "" || utf8.RuneCountInString(input.AddressLine) > 255 {
		return input, errors.New("invalid_delivery_address")
	}
	return input, nil
}

func LookupOriginAddress(db *gorm.DB, livestreamID *string, sellerID string, lock bool) (models.DeliveryAddress, error) {
	query := func() *gorm.DB {
		q := db.Session(&gorm.Session{})
		if lock {
			// A shared lock prevents concurrent pickup edits until checkout commits
			// without serializing concurrent buyers purchasing from the same seller.
			q = q.Clauses(clause.Locking{Strength: "SHARE"})
		}
		return q
	}
	if livestreamID != nil {
		var pickup models.LivestreamPickup
		err := query().Take(&pickup, "livestream_id = ?", *livestreamID).Error
		if err == nil {
			return pickup.Address, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return models.DeliveryAddress{}, err
		}
	}
	var settings models.ShippingSettings
	err := query().Take(&settings, "seller_id = ?", sellerID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return models.DeliveryAddress{}, errors.New("shipping_pickup_required")
	}
	if err != nil {
		return models.DeliveryAddress{}, err
	}
	return settings.Pickup, nil
}
