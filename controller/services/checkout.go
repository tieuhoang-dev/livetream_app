package services

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"livesteam_app/config"
	"livesteam_app/internal/finance"
	"livesteam_app/internal/money"
	"livesteam_app/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed provinces.json
var provinceData []byte
var provinceNames = func() map[string]string {
	var rows []struct{ Code, Name string }
	if err := json.Unmarshal(provinceData, &rows); err != nil {
		panic(err)
	}
	result := make(map[string]string, len(rows))
	for _, row := range rows {
		result[row.Code] = row.Name
	}
	return result
}()
var deliveryPhone = regexp.MustCompile(`^(0[0-9]{9,10}|\+84[0-9]{9,10})$`)

type OrderInput struct {
	ProductID     string                 `json:"product_id"`
	Quantity      int                    `json:"quantity"`
	LivestreamID  *string                `json:"livestream_id"`
	PaymentMethod string                 `json:"payment_method"`
	Delivery      models.DeliveryAddress `json:"delivery"`
	Note          string                 `json:"note"`
	RequestID     string                 `json:"request_id"`
	ExpectedTotal *float64               `json:"expected_total"`
}
type CheckoutQuote struct {
	Shipping       *models.ShippingQuoteSnapshot `json:"shipping"`
	UnitPrice      float64                       `json:"unit_price"`
	Quantity       int                           `json:"quantity"`
	ItemsSubtotal  float64                       `json:"items_subtotal"`
	ShippingFee    float64                       `json:"shipping_fee"`
	TotalAmount    float64                       `json:"total_amount"`
	Currency       string                        `json:"currency"`
	ShippingZone   string                        `json:"shipping_zone"`
	PickupProvince string                        `json:"pickup_province"`
}

func normalizeDeliveryArea(input models.DeliveryAddress) (models.DeliveryAddress, error) {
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
	input.ProvinceName = provinceNames[input.ProvinceCode]
	if input.ProvinceName == "" {
		return input, errors.New("invalid_delivery_address")
	}
	if (input.Latitude == nil) != (input.Longitude == nil) {
		return input, errors.New("invalid_delivery_address")
	}
	if input.Latitude != nil {
		lat, lng := *input.Latitude, *input.Longitude
		if math.IsNaN(lat) || math.IsInf(lat, 0) || math.IsNaN(lng) || math.IsInf(lng, 0) || lat < -90 || lat > 90 || lng < -180 || lng > 180 {
			return input, errors.New("invalid_delivery_address")
		}
	}
	return input, nil
}
func normalizeDelivery(input models.DeliveryAddress) (models.DeliveryAddress, error) {
	input, err := normalizeDeliveryArea(input)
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
func moneyCents(value float64) (int64, error) {
	return money.FromFloat(value, money.MaxOrder)
}
func normalizeOrderInput(input OrderInput) (OrderInput, string, error) {
	return normalizeCheckoutInput(input, true)
}
func normalizeCheckoutInput(input OrderInput, completeDelivery bool) (OrderInput, string, error) {
	if input.Quantity <= 0 || input.Quantity > 1000000 {
		return input, "", errors.New("invalid_quantity")
	}
	productID, err := uuid.Parse(input.ProductID)
	if err != nil || productID == uuid.Nil {
		return input, "", errors.New("invalid_checkout_request")
	}
	input.ProductID = productID.String()
	if input.LivestreamID != nil {
		liveID, err := uuid.Parse(*input.LivestreamID)
		if err != nil || liveID == uuid.Nil {
			return input, "", errors.New("invalid_checkout_request")
		}
		canonical := liveID.String()
		input.LivestreamID = &canonical
	}
	input.PaymentMethod = strings.TrimSpace(input.PaymentMethod)
	// Stations are seller drop-off origins, never buyer destinations.
	input.Delivery.StationID, input.Delivery.StationName = 0, ""
	input.Delivery.UseNearestStation = false
	if !completeDelivery && input.PaymentMethod == "" {
		input.PaymentMethod = "cod"
	}
	method,ok:=finance.PaymentMethod(input.PaymentMethod)
	if !ok{return input,"",errors.New("invalid_payment_method")}
	input.PaymentMethod=method
	normalize := normalizeDeliveryArea
	if completeDelivery {
		normalize = normalizeDelivery
	}
	address, err := normalize(input.Delivery)
	if err != nil {
		return input, "", err
	}
	input.Delivery = address
	input.Note = strings.TrimSpace(input.Note)
	if utf8.RuneCountInString(input.Note) > 500 {
		return input, "", errors.New("invalid_checkout_request")
	}
	if completeDelivery && input.RequestID == "" {
		return input, "", errors.New("request_id_required")
	}
	if input.RequestID != "" {
		id, err := uuid.Parse(input.RequestID)
		if err != nil || id == uuid.Nil {
			return input, "", errors.New("invalid_checkout_request")
		}
		input.RequestID = id.String()
	}
	if completeDelivery && input.ExpectedTotal == nil {
		return input, "", errors.New("expected_total_required")
	}
	if input.ExpectedTotal != nil {
		if _, err := moneyCents(*input.ExpectedTotal); err != nil {
			return input, "", errors.New("invalid_checkout_request")
		}
	}
	fingerprint := input
	fingerprint.ExpectedTotal = nil
	fingerprint.RequestID = ""
	body, _ := json.Marshal(fingerprint)
	digest := sha256.Sum256(body)
	return input, hex.EncodeToString(digest[:]), nil
}

type purchaseInfo struct {
	Parcel   models.ProductParcel
	Price    float64
	Stock    int
	SellerID string
	Target   interface{}
}

func checkoutProduct(db *gorm.DB, userID string, input OrderInput, lock bool) (purchaseInfo, error) {
	query := func() *gorm.DB {
		if lock {
			return db.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		return db.Session(&gorm.Session{})
	}
	var info purchaseInfo
	if input.LivestreamID != nil {
		var live models.Livestream
		if err := query().Take(&live, "id = ?", *input.LivestreamID).Error; err != nil {
			return info, lookupError(err, "livestream_not_found")
		}
		if live.Status != "start" {
			return info, errors.New("livestream_not_active")
		}
		var p models.LivestreamProduct
		if err := query().Where("livestream_id = ? AND product_id = ?", *input.LivestreamID, input.ProductID).Take(&p).Error; err != nil {
			return info, lookupError(err, "product_not_found_in_livestream")
		}
		if p.Status != "active" {
			return info, errors.New("product_not_found_in_livestream")
		}
		info = purchaseInfo{Price: p.DiscountPrice, Stock: p.StockQuantity, SellerID: live.SellerID, Target: &p}
		var product models.Product
		if err := query().Take(&product, "id = ?", input.ProductID).Error; err != nil {
			return info, lookupError(err, "product_not_found")
		}
		if product.SellerID!=live.SellerID{return info,errors.New("forbidden")}
		info.Parcel = product.Parcel
	} else {
		var p models.Product
		if err := query().Take(&p, "id = ?", input.ProductID).Error; err != nil {
			return info, lookupError(err, "product_not_found")
		}
		info = purchaseInfo{Price: p.Price, Stock: p.StockQuantity, SellerID: p.SellerID, Target: &p}
		info.Parcel = p.Parcel
	}
	if userID == info.SellerID {
		return info, errors.New("cannot_buy_own_product")
	}
	if info.Stock < input.Quantity {
		return info, errors.New("insufficient_stock")
	}
	return info, nil
}
func checkoutPickup(db *gorm.DB, input OrderInput, sellerID string, lock bool) (models.DeliveryAddress, error) {
	query := func() *gorm.DB {
		q := db.Session(&gorm.Session{})
		if lock {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		return q
	}
	if input.LivestreamID != nil {
		var pickup models.LivestreamPickup
		err := query().Take(&pickup, "livestream_id = ?", *input.LivestreamID).Error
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
func QuoteOrder(ctx context.Context, userID string, input OrderInput) (CheckoutQuote, error) {
	input, _, err := normalizeCheckoutInput(input, false)
	if err != nil {
		return CheckoutQuote{}, err
	}
	prepared, err := prepareCheckout(ctx, config.DB.WithContext(ctx), userID, input)
	return prepared.Quote, err
}
func replayOrder(db *gorm.DB, userID, key, hash string, expected *float64) (*models.Order, error) {
	if key == "" {
		return nil, nil
	}
	var order models.Order
	err := db.Where("user_id = ? AND request_key = ?", userID, key).Take(&order).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if order.RequestHash != hash {
		return nil, errors.New("duplicate_request_conflict")
	}
	if expected != nil {
		want, err := moneyCents(*expected)
		got, storedErr := moneyCents(order.TotalAmount)
		if err != nil || storedErr != nil || want != got { return nil, errors.New("checkout_changed") }
	}
	return &order, nil
}
func GetShippingSettings(ctx context.Context, sellerID string) (*models.ShippingSettings, error) {
	var row models.ShippingSettings
	err := config.DB.WithContext(ctx).Take(&row, "seller_id = ?", sellerID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}
func SaveShippingSettings(ctx context.Context, sellerID string, row models.ShippingSettings) (*models.ShippingSettings, error) {
	address, err := normalizePickup(ctx, row.Pickup)
	if err != nil {
		return nil, err
	}
	row.Pickup = address
	row.SellerID = sellerID
	if err := config.DB.WithContext(ctx).Save(&row).Error; err != nil {
		return nil, err
	}
	sellerShippingChanged(sellerID)
	return &row, nil
}
