package routes

import (
	"livesteam_app/config"
	"github.com/gin-gonic/gin"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"
)

func SetupLivestreamRoutes(r *gin.Engine) {
	publicLiveGroup := r.Group("/api/livestreams")
	publicLiveGroup.Use(middlewares.RateLimit(config.RedisClient, "public_read", 30, 10, middlewares.IPIdentifier))
	publicLiveGroup.GET("", controllers.ListLivestreams)
	publicLiveGroup.GET("/:livestream_id", controllers.GetLivestream)
	publicLiveGroup.GET("/:livestream_id/products", controllers.ListLivestreamProducts)
	liveGroup := r.Group("/api/livestreams", middlewares.AuthMiddleware())
	liveGroup.Use(middlewares.RateLimit(config.RedisClient, "livestream", 20, 5, middlewares.UserIdentifier))
	liveGroup.POST("/:livestream_id/media-token", middlewares.RateLimit(config.RedisClient, "live_media", 5, 1, middlewares.UserIdentifier), controllers.CreateLiveMediaSession)
	liveGroup.GET("/:livestream_id/pickup", controllers.GetLivePickup)
	liveGroup.PUT("/:livestream_id/pickup", controllers.SaveLivePickup)
	liveGroup.POST("/:livestream_id/end", controllers.EndLive)
	liveGroup.POST("/:livestream_id/products", controllers.AddProductToLivestream)
	liveGroup.DELETE("/:livestream_id/products/:product_id", controllers.RemoveProductFromLivestream)
}
