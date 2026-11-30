package routes

import (
	"livesteam_app/config"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"
	"livesteam_app/models"

	"github.com/gin-gonic/gin"
)

func SetupProductRoutes(r *gin.Engine) {
	public := r.Group("/api/products")
	public.GET("", controllers.ListProducts)
	public.GET("/:product_id", controllers.GetProduct)
	owner := r.Group("/api/products", middlewares.AuthMiddleware())
	owner.Use(middlewares.RateLimit(
		config.RedisClient,
		"product_owner",
		10,
		2,
		func(c *gin.Context) string {
			user, exists := c.Get("user")
			if !exists {
				return ""
			}
			return user.(models.User).ID
		},
	))
	owner.POST("", controllers.CreateProduct)
	owner.POST("/images", controllers.UploadProductImage)
	owner.PATCH("/:product_id", controllers.UpdateProduct)
	owner.DELETE("/:product_id", controllers.DeleteProduct)
	owner.POST("/:product_id/stock", controllers.AdjustProductStock)
}
