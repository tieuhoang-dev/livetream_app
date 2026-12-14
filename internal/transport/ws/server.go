// Package ws adapts domain services to the shared realtime service.
// It does not own connections, write pumps or global client maps.
package ws

import (
	"context"
	"encoding/json"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"livesteam_app/internal/apperrors"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/realtime"
	"livesteam_app/internal/transport/http/middleware"
)

func Setup(r *gin.Engine) {
	hub := realtime.NewWithLimiter(func(ctx context.Context, token string) (realtime.Identity, error) {
		user, expiry, err := middleware.Authenticate(ctx, token)
		if err != nil {
			return realtime.Identity{}, realtime.Fail("unauthorized", 401)
		}
		return realtime.Identity{ID: user.ID, Username: user.Username, Avatar: user.Avatar, ExpiresAt: expiry}, nil
	}, messageLimiter(database.RedisClient))
	realtime.Bus = hub
	registerLives(hub)
	registerOrders(hub)
	registerComments(hub)
	registerShipping(hub)
	registerChat(hub)
	r.GET("/api/ws", middleware.RateLimit(database.RedisClient, "ws_connect", 10, 1, middleware.IPIdentifier), func(c *gin.Context) {
		hub.ServeHTTPWithIP(c.Writer, c.Request, c.ClientIP())
	})
}

func register(hub *realtime.Service, name string, private bool, fn realtime.Handler) {
	hub.Register(name, func(ctx context.Context, c *realtime.Client, req realtime.Request) (any, error) {
		if private && c.Identity().ID == "" {
			return nil, realtime.Fail("unauthorized", 401)
		}
		data, err := fn(ctx, c, req)
		return data, publicError(err)
	})
}

func publicError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*realtime.Error); ok {
		return err
	}
	status, message := apperrors.Public(err)
	return realtime.Fail(message, status)
}

func decode(req realtime.Request, out any) error {
	if len(req.Payload) == 0 {
		req.Payload = json.RawMessage(`{}`)
	}
	if json.Unmarshal(req.Payload, out) != nil || binding.Validator.ValidateStruct(out) != nil {
		return realtime.Fail("invalid_query", 400)
	}
	return nil
}

func snapshot(fn func(context.Context) (realtime.Snapshot, error)) realtime.Loader {
	return func(ctx context.Context) (realtime.Snapshot, error) {
		data, err := fn(ctx)
		return data, publicError(err)
	}
}
