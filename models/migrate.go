package models

import (
	"fmt"
	"log"

	"gorm.io/gorm"
)

func MigrateAll(db *gorm.DB) error {
	if err := migrateLivestreamProductReference(db); err != nil {
		return fmt.Errorf("livestream product migration: %w", err)
	}
	if err := preflightBusinessIntegrity(db); err != nil {
		return fmt.Errorf("business integrity preflight: %w", err)
	}
	err := db.AutoMigrate(
		&User{},
		&Session{},
		&RefreshToken{},
		&UploadAllocation{},
		&UploadQuotaLock{},
		&Wallet{},
		&Transaction{},
		&Product{},
		&OrderItem{},
		&Order{},
		&Payment{},
		&LivestreamProduct{},
		&Livestream{},
		&LiveMediaBinding{},
		&LiveCoordination{},
		&ShippingSettings{},
		&OrderDelivery{},
		&LivestreamPickup{},
	)

	if err != nil {
		return fmt.Errorf("AutoMigrate: %w", err)
	}

	if err := ensureBusinessIntegrity(db); err != nil {
		return fmt.Errorf("business integrity constraints: %w", err)
	}

	log.Println("MySQL AutoMigrate completed successfully")
	return nil
}
