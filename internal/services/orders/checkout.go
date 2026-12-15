package orders

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	carrier "livesteam_app/internal/platform/shipping"
	"livesteam_app/internal/services/common"
	"livesteam_app/internal/services/shipping"
)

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

func normalizeOrderInput(input OrderInput) (OrderInput, string, error) {
	return normalizeCheckoutInput(input, true)
}

func normalizeCheckoutInput(input OrderInput, completeDelivery bool) (OrderInput, string, error) {
	if input.Quantity <= 0 || input.Quantity > 1000000 {
		return input, "", errors.New("invalid_quantity")
	}
	if _, err := uuid.Parse(input.ProductID); err != nil {
		return input, "", errors.New("invalid_checkout_request")
	}
	if input.LivestreamID != nil {
		if _, err := uuid.Parse(*input.LivestreamID); err != nil {
			return input, "", errors.New("invalid_checkout_request")
		}
	}
	input.PaymentMethod = strings.TrimSpace(input.PaymentMethod)
	// Stations are seller drop-off origins, never buyer destinations.
	input.Delivery.StationID, input.Delivery.StationName = 0, ""
	input.Delivery.UseNearestStation = false
	if !completeDelivery && input.PaymentMethod == "" {
		input.PaymentMethod = "cod"
	}
	if input.PaymentMethod != "cod" && input.PaymentMethod != "bank_transfer" && input.PaymentMethod != "manual" {
		return input, "", errors.New("invalid_payment_method")
	}
	normalize := shipping.NormalizeDeliveryArea
	if completeDelivery {
		normalize = shipping.NormalizeDelivery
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
	if input.RequestID != "" {
		id, err := uuid.Parse(input.RequestID)
		if err != nil {
			return input, "", errors.New("invalid_checkout_request")
		}
		input.RequestID = id.String()
	}
	if input.ExpectedTotal != nil {
		if _, err := common.MoneyCents(*input.ExpectedTotal); err != nil {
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

const checkoutProductColumns = "id, seller_id, price, stock_quantity, parcel_weight_grams, parcel_length_cm, parcel_width_cm, parcel_height_cm"

func checkoutProduct(db *gorm.DB, userID string, input OrderInput, lock bool) (purchaseInfo, error) {
	readGuard := func() *gorm.DB {
		if lock {
			return db.Clauses(clause.Locking{Strength: "SHARE"})
		}
		return db.Session(&gorm.Session{})
	}
	writeGuard := func() *gorm.DB {
		if lock {
			return db.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		return db.Session(&gorm.Session{})
	}
	var info purchaseInfo
	if input.LivestreamID != nil {
		var live models.Livestream
		if err := readGuard().Select("id", "seller_id", "status").Take(&live, "id = ?", *input.LivestreamID).Error; err != nil {
			return info, common.LookupError(err, "livestream_not_found")
		}
		if live.Status != "start" {
			return info, errors.New("livestream_not_active")
		}
		var p models.LivestreamProduct
		if err := writeGuard().Select("id", "discount_price", "stock_quantity", "status").
			Where("livestream_id = ? AND product_id = ?", *input.LivestreamID, input.ProductID).Take(&p).Error; err != nil {
			return info, common.LookupError(err, "product_not_found_in_livestream")
		}
		if p.Status != "active" {
			return info, errors.New("product_not_found_in_livestream")
		}
		info = purchaseInfo{Price: p.DiscountPrice, Stock: p.StockQuantity, SellerID: live.SellerID, Target: &p}
		var product models.Product
		if err := readGuard().Select("id", "parcel_weight_grams", "parcel_length_cm", "parcel_width_cm", "parcel_height_cm").
			Take(&product, "id = ?", input.ProductID).Error; err != nil {
			return info, common.LookupError(err, "product_not_found")
		}
		info.Parcel = product.Parcel
	} else {
		var p models.Product
		if err := writeGuard().Select(checkoutProductColumns).Take(&p, "id = ?", input.ProductID).Error; err != nil {
			return info, common.LookupError(err, "product_not_found")
		}
		info = purchaseInfo{Price: p.Price, Stock: p.StockQuantity, SellerID: p.SellerID, Target: &p, Parcel: p.Parcel}
	}
	if userID == info.SellerID {
		return info, errors.New("cannot_buy_own_product")
	}
	if info.Stock < input.Quantity {
		return info, errors.New("insufficient_stock")
	}
	return info, nil
}

type preparedCheckout struct {
	Info      purchaseInfo
	Pickup    models.DeliveryAddress
	Recipient models.DeliveryAddress
	Quote     CheckoutQuote
	Version   string
}

func checkoutVersion(info purchaseInfo, pickup models.DeliveryAddress) string {
	body, _ := json.Marshal(struct {
		Price  float64
		Seller string
		Parcel models.ProductParcel
		Pickup models.DeliveryAddress
	}{info.Price, info.SellerID, info.Parcel, pickup})
	hash := sha256.Sum256(body)
	return hex.EncodeToString(hash[:])
}

func prepareCheckout(ctx context.Context, db *gorm.DB, userID string, input OrderInput) (preparedCheckout, error) {
	var result preparedCheckout
	info, err := checkoutProduct(db, userID, input, false)
	if err != nil {
		return result, err
	}
	pickup, err := shipping.LookupOriginAddress(db, input.LivestreamID, info.SellerID, false)
	if err != nil {
		return result, err
	}
	if !common.ValidProductParcel(info.Parcel) {
		return result, errors.New("shipping_product_incomplete")
	}
	if info.Parcel.WeightGrams > carrier.MaxParcelWeightGrams/input.Quantity || info.Parcel.HeightCM > carrier.MaxParcelDimensionCM/input.Quantity {
		return result, errors.New("shipping_invalid_parcel")
	}
	parcel := models.ProductParcel{
		WeightGrams: info.Parcel.WeightGrams * input.Quantity,
		LengthCM:    info.Parcel.LengthCM,
		WidthCM:     info.Parcel.WidthCM,
		HeightCM:    info.Parcel.HeightCM * input.Quantity,
	}
	unit, err := common.MoneyCents(info.Price)
	if err != nil {
		return result, err
	}
	if unit > 100000000000000/int64(input.Quantity) {
		return result, errors.New("invalid_price")
	}
	subtotal := unit * int64(input.Quantity)
	provider, err := carrier.Default()
	if err != nil {
		return result, err
	}
	canonicalPickup := pickup
	if pickup.StationID > 0 {
		canonicalPickup, err = shipping.ResolveStationPickup(ctx, provider, pickup)
		if err != nil {
			return result, err
		}
	}
	from, err := shipping.CarrierRoute(ctx, provider, canonicalPickup, true)
	if err != nil {
		if err.Error() == "shipping_address_required" || err.Error() == "shipping_address_unavailable" {
			return result, errors.New("shipping_pickup_area_required")
		}
		return result, err
	}
	to, err := shipping.CarrierRoute(ctx, provider, input.Delivery, false)
	if err != nil {
		return result, err
	}
	cod := int64(0)
	if input.PaymentMethod == "cod" {
		cod = (subtotal + 99) / 100
	}
	fee, err := provider.Quote(ctx, carrier.QuoteRequest{
		From:          from,
		To:            to,
		Parcel:        carrier.Parcel{WeightGrams: parcel.WeightGrams, LengthCM: parcel.LengthCM, WidthCM: parcel.WidthCM, HeightCM: parcel.HeightCM},
		DeclaredValue: (subtotal + 99) / 100,
		CODValue:      cod,
	})
	if err != nil {
		return result, err
	}
	if fee.Total < 0 || fee.Total > 1000000000000 || subtotal+fee.Total*100 > 100000000000000 {
		return result, errors.New("shipping_unavailable")
	}
	snapshot := &models.ShippingQuoteSnapshot{
		Provider: "ghn", Environment: provider.Environment(), QuoteOnly: true,
		ServiceTypeID: fee.ServiceTypeID, TotalFee: fee.Total, ServiceFee: fee.ServiceFee, InsuranceFee: fee.InsuranceFee,
		Parcel: parcel, QuotedAt: time.Now().UTC(),
	}
	recipient := input.Delivery
	snapshot.OriginType = "seller_address"
	if canonicalPickup.StationID > 0 {
		snapshot.OriginType, snapshot.StationID, snapshot.StationName = "station_dropoff", canonicalPickup.StationID, canonicalPickup.StationName
	}
	canonicalPickup.Ward, recipient.Ward = from.WardName, to.WardName
	result = preparedCheckout{
		Info: info, Pickup: canonicalPickup, Recipient: recipient, Version: checkoutVersion(info, pickup),
		Quote: CheckoutQuote{
			UnitPrice: float64(unit) / 100, Quantity: input.Quantity, ItemsSubtotal: float64(subtotal) / 100,
			ShippingFee: float64(fee.Total), TotalAmount: float64(subtotal)/100 + float64(fee.Total),
			Currency: "VND", ShippingZone: "carrier", PickupProvince: pickup.ProvinceName, Shipping: snapshot,
		},
	}
	return result, nil
}

func QuoteOrder(ctx context.Context, userID string, input OrderInput) (CheckoutQuote, error) {
	input, _, err := normalizeCheckoutInput(input, false)
	if err != nil {
		return CheckoutQuote{}, err
	}
	prepared, err := prepareCheckout(ctx, database.DB.WithContext(ctx), userID, input)
	return prepared.Quote, err
}

func replayOrder(db *gorm.DB, userID, key, hash string) (*models.Order, error) {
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
	return &order, nil
}
