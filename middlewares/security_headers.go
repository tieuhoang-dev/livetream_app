package middlewares

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// API responses may contain private information even without an Authorization
// header (login, OTP and public/private mixed routes). Static images retain
// their existing caching behavior. HSTS is safe on HTTPS; HTTP browsers ignore it.
func SecurityHeaders(production bool) gin.HandlerFunc {
	return func(c *gin.Context){
		c.Header("X-Content-Type-Options","nosniff")
		c.Header("X-Frame-Options","DENY")
		c.Header("Referrer-Policy","no-referrer")
		c.Header("Permissions-Policy","camera=(), microphone=(), geolocation=()")
		if production||c.Request.TLS!=nil{c.Header("Strict-Transport-Security","max-age=31536000")}
		path:=c.Request.URL.Path
		if path=="/api"||strings.HasPrefix(path,"/api/"){
			c.Header("Cache-Control","no-store")
			c.Header("Content-Security-Policy","default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		} else if path=="/teststudio"||strings.HasPrefix(path,"/teststudio/"){
			c.Header("Cache-Control","no-store")
			// Developer tool intentionally connects to configurable test APIs.
			c.Header("Content-Security-Policy","default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: http: https:; connect-src 'self' http: https: ws: wss:; worker-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; object-src 'none'")
		} else {
			c.Header("Content-Security-Policy","default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; sandbox")
		}
		c.Next()
	}
}
