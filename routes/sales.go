package routes

import (
	"livesteam_app/config"
	"github.com/gin-gonic/gin"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"
)

func SetupSalesRoutes(r *gin.Engine) {
	salesGroup := protected(r.Group("/api/sales"), middlewares.RateLimit(config.RedisClient, "orders_sales", 20, 5, middlewares.VerifiedUserIdentifier))
	salesGroup.handle("GET", "/shipping-settings", controllers.GetShippingSettings)
	salesGroup.handle("PUT", "/shipping-settings", controllers.SaveShippingSettings)
	salesGroup.handle("GET", "/offline", controllers.ListOfflineSales)
	salesGroup.handle("GET", "/offline/:order_id", controllers.GetOfflineSale)
	salesGroup.handle("GET", "/orders", controllers.ListSellerOrders)
	salesGroup.handle("GET", "/orders/:order_id", controllers.GetSellerOrder)
	salesGroup.handle("POST", "/orders/:order_id/pay", controllers.PayOrder, middlewares.RateLimit(config.RedisClient, "order_payment", 5, 1, middlewares.VerifiedUserIdentifier))
	salesGroup.handle("POST", "/orders/:order_id/refund", controllers.RefundOrder, middlewares.RateLimit(config.RedisClient, "order_payment", 5, 1, middlewares.VerifiedUserIdentifier))

}
