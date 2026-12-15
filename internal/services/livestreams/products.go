package livestreams

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/services/common"
	"livesteam_app/internal/services/products"
)

// AddProductToLivestream reserves stock for the live so ordinary and live orders
// cannot sell the same units. Removing returns unsold stock to the product.
func AddProductToLivestream(userID, livestreamID, productID string, discountPrice float64, stockQuantity int, isPinned bool) error {
	return common.TransactLive(livestreamID, func(tx *gorm.DB) error {
		live, err := OwnedLivestreamTx(tx, userID, livestreamID)
		if err != nil {
			return err
		}
		return attachProduct(tx, live, userID, productID, discountPrice, stockQuantity, isPinned)
	})
}

// CreateLivestreamProduct creates and reserves in the same transaction; a failed
// live attachment leaves no orphan catalog product and cannot deduct stock twice.
func CreateLivestreamProduct(ctx context.Context, userID, liveID string, input products.CreateProductInput, discount float64, quantity int, pinned bool) (*models.Product, error) {
	var product *models.Product
	err := database.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		live, err := OwnedLivestreamTx(tx, userID, liveID)
		if err != nil {
			return err
		}
		if live.Status != "start" {
			return errors.New("livestream_not_active")
		}
		product, err = products.CreateProductTx(tx, userID, input)
		if err != nil {
			return err
		}
		return attachProduct(tx, live, userID, product.ID, discount, quantity, pinned)
	})
	if err != nil {
		return nil, err
	}
	common.LiveChanged(liveID)
	return product, nil
}

func attachProduct(tx *gorm.DB, live *models.Livestream, userID, productID string, discount float64, quantity int, pinned bool) error {
	if live.Status != "start" {
		return errors.New("livestream_not_active")
	}
	if quantity <= 0 {
		return errors.New("invalid_quantity")
	}
	price, err := products.ProductPrice(discount)
	if err != nil {
		return err
	}
	var old models.LivestreamProduct
	err = tx.Where("livestream_id = ? AND product_id = ?", live.ID, productID).Take(&old).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	if err == nil && old.Status != common.RemovedLivestreamProductStatus {
		return errors.New("product_already_in_livestream")
	}
	product, err := products.OwnedProductTx(tx, userID, productID)
	if err != nil {
		return err
	}
	if product.StockQuantity < quantity {
		return errors.New("insufficient_stock")
	}
	allocation := models.LivestreamProduct{
		ID: uuid.NewString(), LivestreamID: live.ID, ProductCode: productID,
		DiscountPrice: price, PriceAtPurchase: product.Price,
		ProductName: product.Name, ProductImage: product.ImageURL, Description: product.Description,
		StockQuantity: quantity, IsPinned: pinned, Status: "active",
	}
	if old.ID != "" {
		allocation.ID = old.ID
		err = tx.Save(&allocation).Error
	} else {
		err = tx.Create(&allocation).Error
	}
	if err != nil {
		return err
	}
	return tx.Model(product).Update("stock_quantity", product.StockQuantity-quantity).Error
}

func RemoveProductFromLivestream(userID, livestreamID, productID string) error {
	return common.TransactLive(livestreamID, func(tx *gorm.DB) error {
		if _, err := OwnedLivestreamTx(tx, userID, livestreamID); err != nil {
			return err
		}
		var liveProduct models.LivestreamProduct
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id", "stock_quantity", "status").
			Where("livestream_id = ? AND product_id = ?", livestreamID, productID).
			Take(&liveProduct).Error; err != nil {
			return common.LookupError(err, "product_not_found_in_livestream")
		}
		var activeOrderMarker int
		if err := tx.Model(&models.Order{}).
			Select("1").
			Joins("JOIN order_items ON order_items.order_id = orders.id").
			Where("orders.livestream_id = ? AND order_items.product_id = ? AND orders.status IN ?", livestreamID, productID, []string{"pending", "paid"}).
			Limit(1).Scan(&activeOrderMarker).Error; err != nil {
			return err
		}
		if activeOrderMarker == 1 {
			return errors.New("product_has_active_orders")
		}
		if err := products.RestoreCatalogStockTx(tx, productID, liveProduct.StockQuantity); err != nil {
			return err
		}
		return tx.Model(&liveProduct).Updates(map[string]any{"status": common.RemovedLivestreamProductStatus, "stock_quantity": 0, "is_pinned": false}).Error
	})
}
