package ws

import (
	"context"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/platform/realtime"
)

func registerOrders(hub *realtime.Service) {
	register(hub, "orders.subscribe", true, func(ctx context.Context, c *realtime.Client, req realtime.Request) (any, error) {
		return gin.H{"subscribed": true}, c.Subscribe(req.SubscriptionID, "user:"+c.Identity().ID, func(context.Context) (realtime.Snapshot, error) {
			return realtime.Snapshot{Data: gin.H{"resync": true}}, nil
		}, false)
	})
}
