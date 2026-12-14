package migrations

import (
	"fmt"
	"log"

	"gorm.io/gorm"
	"livesteam_app/internal/models"
)

func MigrateAll(db *gorm.DB) error {
	if err := migrateLivestreamProductReference(db); err != nil {
		return fmt.Errorf("livestream product migration: %w", err)
	}
	err := db.AutoMigrate(
		&models.User{},
		&models.Wallet{},
		&models.Transaction{},
		&models.Product{},
		&models.OrderItem{},
		&models.Order{},
		&models.Payment{},
		&models.LivestreamProduct{},
		&models.Livestream{},
		&models.ShippingSettings{},
		&models.OrderDelivery{},
		&models.LivestreamPickup{},
	)

	if err != nil {
		return fmt.Errorf("AutoMigrate: %w", err)
	}

	log.Println("MySQL AutoMigrate completed successfully")
	return nil
}
