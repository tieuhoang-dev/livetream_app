package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/middlewares"
)

// protectedGroup verifies signed claims before per-user quotas and requires
// durable session validation for every private operation.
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
	// Public routes are registered separately. Private reads and writes must
	// reject revoked or inactive accounts after the per-user quotas.
	handlers=append(handlers,middlewares.RequireLiveSession)
	g.group.Handle(method, path, append(handlers, controller)...)
}
