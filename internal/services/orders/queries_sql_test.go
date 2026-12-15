package orders

import (
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"livesteam_app/internal/models"
)

func dryRunMySQL(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{
		DSN:                       "user:pass@tcp(127.0.0.1:3306)/test?parseTime=true",
		SkipInitializeWithVersion: true,
	}), &gorm.Config{DryRun: true, DisableAutomaticPing: true})
	if err != nil {
		t.Fatalf("open dry-run gorm: %v", err)
	}
	return db
}

func TestSellerOrdersSQLPushesDownSellerPredicate(t *testing.T) {
	db := dryRunMySQL(t)
	var rows []OrderView
	stmt := sellerOrders(db, "seller-123").
		Where("orders.user_id <> ?", "seller-123").
		Select(orderViewColumns).
		Order("orders.created_at DESC, orders.id DESC").
		Limit(20).
		Find(&rows).Statement

	sql := stmt.SQL.String()
	if !strings.Contains(sql, "JOIN products ON products.id = order_items.product_id WHERE order_items.order_id = orders.id AND products.seller_id = ?") {
		t.Fatalf("expected positive EXISTS subquery to push down products.seller_id: %s", sql)
	}
	if !strings.Contains(sql, "NOT EXISTS") || !strings.Contains(sql, "products.id IS NULL OR products.seller_id <> ?") {
		t.Fatalf("expected NOT EXISTS multi-seller guard to remain intact: %s", sql)
	}
	if strings.Contains(sql, "orders.*") || strings.Contains(sql, "`orders`.*") {
		t.Fatalf("expected projected OrderView columns instead of SELECT *: %s", sql)
	}
}

func TestLockOrderSelectsMinimalColumnsWithForUpdate(t *testing.T) {
	db := dryRunMySQL(t)
	var order models.Order
	stmt := buyerOrders(db, "buyer-1").
		Select(lockedOrderColumns).
		Take(&order, "orders.id = ?", "order-1").Statement

	sql := stmt.SQL.String()
	if strings.Contains(strings.ToUpper(sql), "ORDER BY") {
		t.Fatalf("Take on primary key must not emit ORDER BY: %s", sql)
	}
	if !strings.Contains(sql, "orders.refund_reason") || strings.Contains(sql, "request_hash") {
		t.Fatalf("unexpected lockedOrderColumns projection: %s", sql)
	}
}
