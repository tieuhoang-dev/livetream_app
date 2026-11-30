package routes

import (
	"livesteam_app/config"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"

	"github.com/gin-gonic/gin"
)

func SetupProductRoutes(r *gin.Engine) {
	public := r.Group("/api/products")
	public.Use(middlewares.RateLimit(config.RedisClient, "public_read", 30, 10, middlewares.IPIdentifier))
	public.GET("", controllers.ListProducts)
	public.GET("/:product_id", controllers.GetProduct)
	owner := protected(r.Group("/api/products"), middlewares.RateLimit(
		config.RedisClient,
		"product_owner",
		10,
		2,
		middlewares.VerifiedUserIdentifier,
	))
	owner.handle("POST", "", controllers.CreateProduct)
	owner.handle("POST", "/images", controllers.UploadProductImage)
	owner.handle("PATCH", "/:product_id", controllers.UpdateProduct)
	owner.handle("DELETE", "/:product_id", controllers.DeleteProduct)
	owner.handle("POST", "/:product_id/stock", controllers.AdjustProductStock)
}
