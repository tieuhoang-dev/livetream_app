package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/transport/http/handlers"
	"livesteam_app/internal/transport/http/middleware"
)

func SetupProductRoutes(r *gin.Engine) {
	public := r.Group("/api/products")
	public.Use(middleware.RateLimit(database.RedisClient, "public_read", 30, 10, middleware.IPIdentifier))
	public.GET("", handlers.ListProducts)
	public.GET("/:product_id", handlers.GetProduct)
	owner := protected(r.Group("/api/products"), middleware.RateLimit(
		database.RedisClient,
		"product_owner",
		10,
		2,
		middleware.VerifiedUserIdentifier,
	))
	owner.handle("POST", "", handlers.CreateProduct)
	owner.handle("POST", "/images", handlers.UploadProductImage)
	owner.handle("PATCH", "/:product_id", handlers.UpdateProduct)
	owner.handle("DELETE", "/:product_id", handlers.DeleteProduct)
	owner.handle("POST", "/:product_id/stock", handlers.AdjustProductStock)
}
