package routes

import (
	"livesteam_app/config"
	"github.com/gin-gonic/gin"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"
)

func SetupOrderRoutes(r *gin.Engine) {
	orderGroup := protected(r.Group("/api/orders"), middlewares.RateLimit(config.RedisClient, "orders_sales", 20, 5, middlewares.VerifiedUserIdentifier))
	orderGroup.handle("GET", "", controllers.ListOrders)
	orderGroup.handle("POST", "/quote", controllers.QuoteOrder, middlewares.RateLimit(config.RedisClient, "order_quote", 5, 1, middlewares.VerifiedUserIdentifier))
	orderGroup.handle("GET", "/:order_id", controllers.GetOrder)
	orderGroup.handle("POST", "", controllers.OrderProduct)
	orderGroup.handle("POST", "/:order_id/pay", controllers.PayOrder, middlewares.RateLimit(config.RedisClient, "order_payment", 5, 1, middlewares.VerifiedUserIdentifier))
	orderGroup.handle("POST", "/:order_id/cancel", controllers.CancelOrder)
	orderGroup.handle("POST", "/:order_id/refund", controllers.RefundOrder, middlewares.RateLimit(config.RedisClient, "order_payment", 5, 1, middlewares.VerifiedUserIdentifier))

}
