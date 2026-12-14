package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/transport/http/middleware"
)

// protectedGroup ensures account validation is always attached after every
// group/endpoint-specific limit and before the business handler.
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
	chain := middleware.AuthenticatedHandlers(limits...)
	g.group.Handle(method, path, append(chain, controller)...)
}
