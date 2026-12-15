package shipping

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/services/common"
)

func GetShippingSettings(ctx context.Context, sellerID string) (*models.ShippingSettings, error) {
	var row models.ShippingSettings
	err := database.DB.WithContext(ctx).Take(&row, "seller_id = ?", sellerID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

func HasShippingSettings(ctx context.Context, sellerID string) (bool, error) {
	var marker int
	err := database.DB.WithContext(ctx).Model(&models.ShippingSettings{}).
		Select("1").Where("seller_id = ?", sellerID).Limit(1).Scan(&marker).Error
	return marker == 1, err
}

func SaveShippingSettings(ctx context.Context, sellerID string, row models.ShippingSettings) (*models.ShippingSettings, error) {
	address, err := NormalizePickup(ctx, row.Pickup)
	if err != nil {
		return nil, err
	}
	row.Pickup = address
	row.SellerID = sellerID
	if err := database.DB.WithContext(ctx).Save(&row).Error; err != nil {
		return nil, err
	}
	common.SellerShippingChanged(sellerID)
	return &row, nil
}
