package app

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"livesteam_app/config"
	"livesteam_app/middlewares"
	"livesteam_app/routes"
	"livesteam_app/teststudio"
)

func newRouter() (*gin.Engine, error) {
	settings, err := readSecuritySettings()
	if err != nil { return nil, err }
	if err := os.MkdirAll("uploads", 0755); err != nil {
		return nil, fmt.Errorf("prepare uploads: %w", err)
	}
	router := gin.New()
	router.Use(middlewares.SecurityHeaders(settings.production))
	router.Use(gin.LoggerWithConfig(gin.LoggerConfig{SkipQueryString: true}))
	router.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		log.Print("HTTP handler panic")
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
	}))
	if err := configureTrustedProxies(router, os.Getenv("TRUSTED_PROXIES")); err != nil {
		return nil, err
	}
	// Reject disallowed origins before CORS (including same-host mismatches)
	// and before spending any API quota. No Origin is allowed for native clients.
	router.Use(func(c *gin.Context){
		path:=c.Request.URL.Path
		if (path=="/api"||strings.HasPrefix(path,"/api/"))&&!settings.origins.Allows(c.Request){
			c.AbortWithStatusJSON(http.StatusForbidden,gin.H{"error":"origin_not_allowed"})
			return
		}
		c.Next()
	})
	router.Use(cors.New(cors.Config{
		AllowOriginFunc: settings.origins.Explicit,
		AllowCredentials:true,
		AllowMethods: []string{"GET","POST","PUT","PATCH","DELETE","OPTIONS"},
		AllowHeaders: []string{"Origin","Content-Type","Authorization","X-Session-Request"},
		ExposeHeaders: []string{"Content-Length","Retry-After"},
		MaxAge: 12*time.Hour,
	}))
	// Staging files created during an atomic image write are never public.
	router.Use(func(c *gin.Context){
		if strings.HasPrefix(c.Request.URL.Path,"/uploads/"){
			for _,part:=range strings.Split(strings.TrimPrefix(c.Request.URL.Path,"/uploads/"),"/"){
				if strings.HasPrefix(part,"."){c.AbortWithStatus(http.StatusNotFound);return}
			}
		}
		c.Next()
	})
	router.Static("/uploads", filepath.Join(".", "uploads"))
	if settings.studio {
		router.GET("/teststudio/*path", gin.WrapH(http.StripPrefix("/teststudio", teststudio.Handler())))
	}
	if err := installAPIRateLimits(router, config.RedisClient); err != nil {
		return nil, err
	}
	router.Use(apiOnly(middlewares.LimitRequestBody()))
	routes.Setup(router)
	return router, nil
}
