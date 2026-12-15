package livestreams

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/livekit"
	"livesteam_app/internal/services/common"
	"livesteam_app/internal/services/products"
)

const LiveSignalGrace = 90 * time.Second

func CreateLivestream(ctx context.Context, userID, title string) (*models.Livestream, error) {
	live := &models.Livestream{ID: uuid.NewString(), SellerID: userID, Title: title, Status: "start"}
	// CreatedAt is not the live start time in the legacy schema.
	live.StartedAt = time.Now()
	deadline := live.StartedAt.Add(LiveSignalGrace)
	live.SignalExpiresAt = &deadline
	if err := database.DB.WithContext(ctx).Create(live).Error; err != nil {
		return nil, err
	}
	common.LiveChanged(live.ID)
	return live, nil
}

func OwnedLivestreamTx(tx *gorm.DB, userID, livestreamID string) (*models.Livestream, error) {
	var live models.Livestream
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&live, "id = ?", livestreamID).Error; err != nil {
		return nil, common.LookupError(err, "livestream_not_found")
	}
	if live.SellerID != userID {
		return nil, errors.New("forbidden")
	}
	return &live, nil
}

// EndLivestream returns unreserved stock to the catalog and keeps allocations
// for orders that may still be cancelled or refunded after the live ends.
func EndLivestream(userID, livestreamID string) (*models.Livestream, error) {
	var live *models.Livestream
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		live, err = OwnedLivestreamTx(tx, userID, livestreamID)
		if err != nil {
			return err
		}
		return FinishLivestreamTx(tx, live)
	})
	if err != nil {
		return nil, err
	}
	common.LiveChanged(live.ID)
	common.ShippingChanged(live.ID)
	return live, nil
}

func FinishLivestreamTx(tx *gorm.DB, live *models.Livestream) error {
	var items []models.LivestreamProduct
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "product_id", "stock_quantity").
		Where("livestream_id = ? AND status NOT IN ?", live.ID, []string{common.ClosedLivestreamProductStatus, common.RemovedLivestreamProductStatus}).
		Order("product_id ASC, id ASC").Find(&items).Error; err != nil {
		return err
	}
	if len(items) > 0 {
		ids := make([]string, len(items))
		deltas := make(map[string]int, len(items))
		for i, item := range items {
			ids[i] = item.ID
			if item.StockQuantity != 0 {
				deltas[item.ProductCode] += item.StockQuantity
			}
		}
		if err := products.RestoreCatalogStockBatchTx(tx, deltas); err != nil {
			return err
		}
		if err := tx.Model(&models.LivestreamProduct{}).Where("id IN ?", ids).
			Updates(map[string]interface{}{
				"stock_quantity": 0,
				"status":         common.ClosedLivestreamProductStatus,
			}).Error; err != nil {
			return err
		}
	}
	if live.Status == "end" && live.EndedAt != nil {
		return nil
	}
	endedAt := time.Now()
	live.Status, live.EndedAt = "end", &endedAt
	return tx.Model(live).Updates(map[string]interface{}{"status": live.Status, "ended_at": endedAt, "signal_expires_at": nil}).Error
}

func EndOwnedLivestreams(userID string) ([]string, bool, error) {
	var ids []string
	if err := database.DB.Model(&models.Livestream{}).Where("seller_id = ? AND status = ?", userID, "start").Order("id").Pluck("id", &ids).Error; err != nil {
		return nil, false, err
	}
	// Finish SQL for every live before waiting on media cleanup.
	for _, id := range ids {
		if _, err := EndLivestream(userID, id); err != nil {
			return nil, false, err
		}
	}
	closed := true
	for _, id := range ids {
		if err := livekit.DeleteRoom(id); err != nil {
			closed = false
			log.Printf("Live %s logout media cleanup: %v", id, err)
		}
	}
	return ids, closed, nil
}
