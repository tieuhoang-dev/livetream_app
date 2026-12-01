// Package websocket adapts domain services to the shared realtime service.
// It does not own connections, write pumps or global client maps.
package websocket

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"livesteam_app/config"
	"livesteam_app/internal/apperrors"
	"livesteam_app/internal/realtime"
	"livesteam_app/internal/session"
	"livesteam_app/internal/wslease"
	"livesteam_app/middlewares"
)

func Setup(r *gin.Engine) {
	limits,err:=wslease.FromEnv()
	if err!=nil{panic(err)} // production startup validates these before routing
	leases:=wslease.New(config.RedisClient,limits)
	hub := realtime.NewWithConnectionLimiter(func(ctx context.Context, token string) (realtime.Identity, error) {
		claims, err := middlewares.AuthenticateSession(ctx, token)
		if err != nil {
			if errors.Is(err,session.ErrUnavailable){return realtime.Identity{},realtime.Fail("session_unavailable",503)}
			return realtime.Identity{}, realtime.Fail("unauthorized", 401)
		}
		return realtime.Identity{ID:claims.UserID, Username:claims.Username, Avatar:claims.Avatar, SessionID:claims.SessionID, ExpiresAt:claims.ExpiresAt.Time},nil
	}, messageLimiter(config.RedisClient),leases.Admit,wslease.RenewInterval)
	hub.SetSessionValidator(func(ctx context.Context,id realtime.Identity)error{return session.Validate(ctx,id.ID,id.SessionID)})
	config.Realtime = hub
	registerLives(hub)
	registerComments(hub)
	registerShipping(hub)
	registerChat(hub)
	r.GET("/api/ws", middlewares.RateLimit(config.RedisClient, "ws_connect", 10, 1, middlewares.IPIdentifier), func(c *gin.Context) {
		hub.ServeHTTPWithIP(c.Writer, c.Request, c.ClientIP())
	})
}
func register(hub *realtime.Service, name string, private bool, fn realtime.Handler) {
	hub.Register(name, func(ctx context.Context, c *realtime.Client, req realtime.Request) (any, error) {
		if private && c.Identity().ID == "" {
			return nil, realtime.Fail("unauthorized", 401)
		}
		if private { id:=c.Identity();if err:=session.Validate(ctx,id.ID,id.SessionID);err!=nil{return nil,publicError(err)} }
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
