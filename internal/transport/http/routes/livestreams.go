package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/transport/http/handlers"
	"livesteam_app/internal/transport/http/middleware"
)

func SetupLivestreamRoutes(r *gin.Engine) {
	publicLiveGroup := r.Group("/api/livestreams")
	publicLiveGroup.Use(middleware.RateLimit(database.RedisClient, "public_read", 30, 10, middleware.IPIdentifier))
	publicLiveGroup.GET("", handlers.ListLivestreams)
	publicLiveGroup.GET("/:livestream_id", handlers.GetLivestream)
	publicLiveGroup.GET("/:livestream_id/products", handlers.ListLivestreamProducts)
	liveGroup := protected(r.Group("/api/livestreams"), middleware.RateLimit(database.RedisClient, "livestream", 20, 5, middleware.VerifiedUserIdentifier))
	liveGroup.handle("POST", "/:livestream_id/media-token", handlers.CreateLiveMediaSession, middleware.RateLimit(database.RedisClient, "live_media", 5, 1, middleware.VerifiedUserIdentifier))
	liveGroup.handle("GET", "/:livestream_id/pickup", handlers.GetLivePickup)
	liveGroup.handle("PUT", "/:livestream_id/pickup", handlers.SaveLivePickup)
	liveGroup.handle("POST", "/:livestream_id/end", handlers.EndLive)
	liveGroup.handle("POST", "/:livestream_id/products", handlers.AddProductToLivestream)
	liveGroup.handle("DELETE", "/:livestream_id/products/:product_id", handlers.RemoveProductFromLivestream)
}
