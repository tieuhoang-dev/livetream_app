package products

import (
	"errors"
	"math"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/services/common"
)

type CreateProductInput struct {
	Parcel        *models.ProductParcel `json:"parcel"`
	Name          string                `json:"name"`
	Price         *float64              `json:"price"`
	ImageURL      string                `json:"image_url"`
	StockQuantity *int                  `json:"stock_quantity"`
	Description   string                `json:"description"`
}

type UpdateProductInput struct {
	Parcel      *models.ProductParcel `json:"parcel"`
	Name        *string               `json:"name"`
	Price       *float64              `json:"price"`
	ImageURL    *string               `json:"image_url"`
	Description *string               `json:"description"`
}

type ProductQuery struct {
	common.Pagination
	SellerID            string `form:"seller_id" binding:"omitempty,uuid"`
	Search              string `form:"q" binding:"max=100"`
	InStock             bool   `form:"in_stock"`
	ExcludeLivestreamID string `form:"exclude_livestream_id" binding:"omitempty,uuid"`
}

func ProductPrice(price float64) (float64, error) {
	// Match DECIMAL(10,2); reject values MySQL would round or overflow.
	if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 || price > 99999999.99 || math.Abs(price*100-math.Round(price*100)) > 0.000001 {
		return 0, errors.New("invalid_price")
	}
	return math.Round(price*100) / 100, nil
}

func validProductText(value string, required bool) bool {
	return (!required || value != "") && utf8.RuneCountInString(value) <= 255
}

func validProductImage(value string) bool {
	if !validProductText(value, false) {
		return false
	}
	if value == "" {
		return true
	}
	u, err := url.Parse(value)
	if err != nil {
		return false
	}
	return ((u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil) ||
		(u.Scheme == "" && u.Host == "" && strings.HasPrefix(u.Path, "/uploads/"))
}

func CreateProduct(userID string, input CreateProductInput) (*models.Product, error) {
	return CreateProductTx(database.DB, userID, input)
}

func CreateProductTx(tx *gorm.DB, userID string, input CreateProductInput) (*models.Product, error) {
	if input.Parcel != nil && !common.ValidProductParcel(*input.Parcel) {
		return nil, errors.New("shipping_invalid_parcel")
	}
	input.Name, input.ImageURL, input.Description = strings.TrimSpace(input.Name), strings.TrimSpace(input.ImageURL), strings.TrimSpace(input.Description)
	if !validProductText(input.Name, true) || !validProductText(input.Description, false) || !validProductImage(input.ImageURL) {
		return nil, errors.New("invalid_product")
	}
	if input.StockQuantity == nil || *input.StockQuantity < 0 {
		return nil, errors.New("invalid_quantity")
	}
	if input.Price == nil {
		return nil, errors.New("invalid_price")
	}
	price, err := ProductPrice(*input.Price)
	if err != nil {
		return nil, err
	}
	product := models.Product{
		ID: uuid.NewString(), SellerID: userID, Name: input.Name, Price: price,
		ImageURL: input.ImageURL, StockQuantity: *input.StockQuantity, Description: input.Description,
	}
	if input.Parcel != nil {
		product.Parcel = *input.Parcel
	}
	if err := tx.Create(&product).Error; err != nil {
		return nil, err
	}
	return &product, nil
}

func ListProducts(input ProductQuery) ([]models.Product, int64, error) {
	if !input.Pagination.Valid() || utf8.RuneCountInString(input.Search) > 100 {
		return nil, 0, errors.New("invalid_pagination")
	}
	query := database.DB.Model(&models.Product{})
	if input.SellerID != "" {
		query = query.Where("seller_id = ?", input.SellerID)
	}
	if term := strings.TrimSpace(input.Search); term != "" {
		query = query.Where("name LIKE ? ESCAPE '!'", common.ContainsPattern(term))
	}
	if input.InStock {
		query = query.Where("stock_quantity > 0")
	}
	if input.ExcludeLivestreamID != "" {
		query = query.Where("NOT EXISTS (?)", database.DB.Model(&models.LivestreamProduct{}).Select("1").Where("livestream_products.product_id = products.id AND livestream_products.livestream_id = ? AND status <> ?", input.ExcludeLivestreamID, common.RemovedLivestreamProductStatus))
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	items := make([]models.Product, 0)
	err := query.Order("created_at DESC, id DESC").Offset(input.Offset()).Limit(input.PageSize).Find(&items).Error
	return items, total, err
}

func GetProduct(productID string) (*models.Product, error) {
	var product models.Product
	if err := database.DB.First(&product, "id = ?", productID).Error; err != nil {
		return nil, common.LookupError(err, "product_not_found")
	}
	return &product, nil
}

func OwnedProductTx(tx *gorm.DB, userID, productID string) (*models.Product, error) {
	var product models.Product
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&product, "id = ?", productID).Error; err != nil {
		return nil, common.LookupError(err, "product_not_found")
	}
	if product.SellerID != userID {
		return nil, errors.New("forbidden")
	}
	return &product, nil
}

func UpdateProduct(userID, productID string, input UpdateProductInput) (*models.Product, error) {
	updates := make(map[string]interface{})
	if input.Parcel != nil {
		if !common.ValidProductParcel(*input.Parcel) {
			return nil, errors.New("shipping_invalid_parcel")
		}
		updates["parcel_weight_grams"], updates["parcel_length_cm"] = input.Parcel.WeightGrams, input.Parcel.LengthCM
		updates["parcel_width_cm"], updates["parcel_height_cm"] = input.Parcel.WidthCM, input.Parcel.HeightCM
	}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if !validProductText(name, true) {
			return nil, errors.New("invalid_product")
		}
		updates["name"] = name
	}
	if input.Price != nil {
		price, err := ProductPrice(*input.Price)
		if err != nil {
			return nil, err
		}
		updates["price"] = price
	}
	if input.ImageURL != nil {
		image := strings.TrimSpace(*input.ImageURL)
		if !validProductImage(image) {
			return nil, errors.New("invalid_product")
		}
		updates["image_url"] = image
	}
	if input.Description != nil {
		description := strings.TrimSpace(*input.Description)
		if !validProductText(description, false) {
			return nil, errors.New("invalid_product")
		}
		updates["description"] = description
	}
	if len(updates) == 0 {
		return nil, errors.New("empty_update")
	}
	var product *models.Product
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		product, err = OwnedProductTx(tx, userID, productID)
		if err != nil {
			return err
		}
		// A map preserves explicit zero prices and empty optional fields.
		if err := tx.Model(product).Updates(updates).Error; err != nil {
			return err
		}
		return tx.First(product, "id = ?", productID).Error
	})
	if err == nil && input.Parcel != nil {
		common.ProductShippingChanged(productID)
	}
	return product, err
}

func AdjustProductStock(userID, productID string, delta int) (*models.Product, error) {
	if delta == 0 {
		return nil, errors.New("invalid_quantity")
	}
	var product *models.Product
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		product, err = OwnedProductTx(tx, userID, productID)
		if err != nil {
			return err
		}
		if delta < 0 && delta < -product.StockQuantity {
			return errors.New("insufficient_stock")
		}
		if delta > 0 && product.StockQuantity > int(^uint(0)>>1)-delta {
			return errors.New("invalid_quantity")
		}
		product.StockQuantity += delta
		return tx.Model(product).Update("stock_quantity", product.StockQuantity).Error
	})
	return product, err
}

// DeleteProduct archives the catalog row while preserving order and live snapshots.
func DeleteProduct(userID, productID string) error {
	err := database.DB.Transaction(func(tx *gorm.DB) error {
		product, err := OwnedProductTx(tx, userID, productID)
		if err != nil {
			return err
		}
		return tx.Delete(product).Error
	})
	if err == nil {
		var ids []string
		database.DB.Model(&models.LivestreamProduct{}).Where("product_id = ?", productID).Distinct().Pluck("livestream_id", &ids)
		for _, id := range ids {
			common.LiveChanged(id)
			common.ShippingChanged(id)
		}
	}
	return err
}

func RestoreCatalogStockTx(tx *gorm.DB, productID string, quantity int) error {
	if quantity == 0 {
		return nil
	}
	result := tx.Unscoped().Model(&models.Product{}).Where("id = ?", productID).
		UpdateColumn("stock_quantity", gorm.Expr("stock_quantity + ?", quantity))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("product_not_found")
	}
	return nil
}
