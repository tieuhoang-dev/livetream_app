// Package routes registers each domain without opening storage or starting workers.
package routes

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/transport/ws"
)

func Setup(r *gin.Engine) {
	ws.Setup(r)
	SetupUserRoutes(r)
	SetupProductRoutes(r)
	SetupOrderRoutes(r)
	SetupSalesRoutes(r)
	SetupLivestreamRoutes(r)
	SetupDeliveryRoutes(r)
}
