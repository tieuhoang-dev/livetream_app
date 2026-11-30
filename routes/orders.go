package routes

import (
	"livesteam_app/config"
	"github.com/gin-gonic/gin"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"
)

func SetupOrderRoutes(r *gin.Engine) {
	orderGroup := r.Group("/api/orders", middlewares.AuthMiddleware())
	orderGroup.Use(middlewares.RateLimit(config.RedisClient, "orders_sales", 20, 5, middlewares.UserIdentifier))
	orderGroup.GET("", controllers.ListOrders)
	orderGroup.POST("/quote", middlewares.RateLimit(config.RedisClient, "order_quote", 5, 1, middlewares.UserIdentifier), controllers.QuoteOrder)
	orderGroup.GET("/:order_id", controllers.GetOrder)
	orderGroup.POST("", controllers.OrderProduct)
	orderGroup.POST("/:order_id/pay", middlewares.RateLimit(config.RedisClient, "order_payment", 5, 1, middlewares.UserIdentifier), controllers.PayOrder)
	orderGroup.POST("/:order_id/cancel", controllers.CancelOrder)
	orderGroup.POST("/:order_id/refund", middlewares.RateLimit(config.RedisClient, "order_payment", 5, 1, middlewares.UserIdentifier), controllers.RefundOrder)

}
