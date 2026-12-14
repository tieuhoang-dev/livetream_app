package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/transport/http/handlers"
	"livesteam_app/internal/transport/http/middleware"
)

func SetupSalesRoutes(r *gin.Engine) {
	salesGroup := protected(r.Group("/api/sales"), middleware.RateLimit(database.RedisClient, "orders_sales", 20, 5, middleware.VerifiedUserIdentifier))
	salesGroup.handle("GET", "/shipping-settings", handlers.GetShippingSettings)
	salesGroup.handle("PUT", "/shipping-settings", handlers.SaveShippingSettings)
	salesGroup.handle("GET", "/offline", handlers.ListOfflineSales)
	salesGroup.handle("GET", "/offline/:order_id", handlers.GetOfflineSale)
	salesGroup.handle("GET", "/orders", handlers.ListSellerOrders)
	salesGroup.handle("GET", "/orders/:order_id", handlers.GetSellerOrder)
	salesGroup.handle("POST", "/orders/:order_id/pay", handlers.PayOrder, middleware.RateLimit(database.RedisClient, "order_payment", 5, 1, middleware.VerifiedUserIdentifier))
	salesGroup.handle("POST", "/orders/:order_id/refund", handlers.RefundOrder, middleware.RateLimit(database.RedisClient, "order_payment", 5, 1, middleware.VerifiedUserIdentifier))
}
