package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/transport/http/handlers"
	"livesteam_app/internal/transport/http/middleware"
)

func SetupOrderRoutes(r *gin.Engine) {
	orderGroup := protected(r.Group("/api/orders"), middleware.RateLimit(database.RedisClient, "orders_sales", 20, 5, middleware.VerifiedUserIdentifier))
	orderGroup.handle("GET", "", handlers.ListOrders)
	orderGroup.handle("POST", "/quote", handlers.QuoteOrder, middleware.RateLimit(database.RedisClient, "order_quote", 5, 1, middleware.VerifiedUserIdentifier))
	orderGroup.handle("GET", "/:order_id", handlers.GetOrder)
	orderGroup.handle("POST", "", handlers.OrderProduct)
	orderGroup.handle("POST", "/:order_id/pay", handlers.PayOrder, middleware.RateLimit(database.RedisClient, "order_payment", 5, 1, middleware.VerifiedUserIdentifier))
	orderGroup.handle("POST", "/:order_id/cancel", handlers.CancelOrder)
	orderGroup.handle("POST", "/:order_id/refund", handlers.RefundOrder, middleware.RateLimit(database.RedisClient, "order_payment", 5, 1, middleware.VerifiedUserIdentifier))
}
