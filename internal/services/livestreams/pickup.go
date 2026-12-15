package livestreams

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/services/common"
	"livesteam_app/internal/services/shipping"
)

func GetLivePickup(ctx context.Context, userID, liveID string) (*models.DeliveryAddress, error) {
	address, _, err := GetLivePickupWithStatus(ctx, userID, liveID)
	return address, err
}

func GetLivePickupWithStatus(ctx context.Context, userID, liveID string) (*models.DeliveryAddress, bool, error) {
	db := database.DB.WithContext(ctx)
	var live models.Livestream
	if err := db.Select("id", "seller_id").Take(&live, "id = ?", liveID).Error; err != nil {
		return nil, false, common.LookupError(err, "livestream_not_found")
	}
	if live.SellerID != userID {
		return nil, false, errors.New("forbidden")
	}
	var pickup models.LivestreamPickup
	err := db.Take(&pickup, "livestream_id = ?", liveID).Error
	if err == nil {
		configured, cfgErr := shipping.HasShippingSettings(ctx, userID)
		return &pickup.Address, configured, cfgErr
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}
	settings, err := shipping.GetShippingSettings(ctx, userID)
	if err != nil || settings == nil {
		return nil, false, err
	}
	return &settings.Pickup, true, nil
}

func SaveLivePickup(ctx context.Context, userID, liveID string, input models.DeliveryAddress) (*models.DeliveryAddress, error) {
	address, err := shipping.NormalizePickup(ctx, input)
	if err != nil {
		return nil, err
	}
	err = database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		live, err := OwnedLivestreamTx(tx, userID, liveID)
		if err != nil {
			return err
		}
		if live.Status != "start" {
			return errors.New("livestream_not_active")
		}
		var settings models.ShippingSettings
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("seller_id").Take(&settings, "seller_id = ?", userID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			settings = models.ShippingSettings{SellerID: userID, Pickup: address}
			if err := tx.Create(&settings).Error; err != nil {
				return err
			}
		}
		return tx.Save(&models.LivestreamPickup{LivestreamID: liveID, Address: address}).Error
	})
	if err == nil {
		common.LiveChanged(liveID)
		common.ShippingChanged(liveID)
	}
	return &address, err
}

func PublicLiveOrigin(ctx context.Context, liveID, sellerID string) (any, error) {
	address, err := shipping.LookupOriginAddress(database.DB.WithContext(ctx), &liveID, sellerID, false)
	if err != nil {
		if err.Error() == "shipping_pickup_required" {
			return nil, nil
		}
		return nil, err
	}
	// A seller's home coordinates, phone and street are never public room data.
	result := map[string]any{"province_name": address.ProvinceName, "mode": "seller_address"}
	if address.StationID > 0 {
		result["mode"] = "station_dropoff"
		result["station_id"] = address.StationID
		result["station_name"] = address.StationName
		result["station_address"] = address.AddressLine
	}
	return result, nil
}
