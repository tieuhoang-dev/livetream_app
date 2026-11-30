package routes

import (
	"livesteam_app/config"
	controllers "livesteam_app/controller/http"
	"livesteam_app/middlewares"

	"github.com/gin-gonic/gin"
)

func SetupUserRoutes(r *gin.Engine) {
	userGroup := r.Group("/api/users")
	userGroup.Use(middlewares.RateLimit(
		config.RedisClient,
		"ip",
		5,
		1,
		func(c *gin.Context) string {
			return c.ClientIP()
		},
	))
	userGroup.POST("/register", controllers.RegisterUser)
	userGroup.POST("/verify", controllers.VerifyUser)
	userGroup.POST("/verify/resend", controllers.ResendVerification)
	userGroup.POST("/login", controllers.Login)
	userGroup.POST("/refresh", controllers.Refresh)
	sessions := protected(userGroup, middlewares.RateLimit(config.RedisClient,"session_user",10,2,middlewares.VerifiedUserIdentifier))
	sessions.handle("POST","/logout",controllers.Logout)
	sessions.handle("POST","/logout-all",controllers.LogoutAll)
	sessions.handle("GET","/sessions",controllers.ListSessions)
	sessions.handle("DELETE","/sessions/:id",controllers.DeleteSession)
	userGroup.POST("/password/reset-request", controllers.ResetPasswordRequest)
	userGroup.POST("/password/reset", controllers.ResetPassword)

	profileGroup := protected(userGroup.Group("/me"), middlewares.RateLimit(
		config.RedisClient,
		"user_id",
		5,
		1,
		middlewares.VerifiedUserIdentifier,
	))
	profileGroup.handle("PUT", "", controllers.UpdateProfile)
	profileGroup.handle("POST", "/avatar", controllers.UploadAvatar)

}
