package routes

import (
	"strings"
	"github.com/gin-gonic/gin"
	"livesteam_app/middlewares"
)

// protectedGroup verifies signed claims before per-user quotas and requires
// durable session validation for the selected sensitive operations.
type protectedGroup struct {
	group  *gin.RouterGroup
	limits []gin.HandlerFunc
}

func protected(group *gin.RouterGroup, limits ...gin.HandlerFunc) protectedGroup {
	return protectedGroup{group: group, limits: limits}
}

func (g protectedGroup) handle(method, path string, controller gin.HandlerFunc, extra ...gin.HandlerFunc) {
	limits := make([]gin.HandlerFunc, 0, len(g.limits)+len(extra))
	limits = append(limits, g.limits...)
	limits = append(limits, extra...)
	handlers := middlewares.AuthenticatedHandlers(limits...)
	if path=="/logout"||path=="/logout-all"||path=="/sessions"||path=="/sessions/:id"||
		strings.HasSuffix(path,"/pay")||strings.HasSuffix(path,"/refund")||strings.HasSuffix(path,"/media-token")||g.group.BasePath()=="/api/products"&&path=="/images"||
		path=="/shipping-settings"&&method=="PUT"||strings.HasPrefix(g.group.BasePath(),"/api/users/me") {
		handlers=append(handlers,middlewares.RequireLiveSession)
	}
	g.group.Handle(method, path, append(handlers, controller)...)
}
