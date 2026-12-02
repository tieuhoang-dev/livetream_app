// Package app assembles storage, transports and workers and owns their lifetime.
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"livesteam_app/config"
	"livesteam_app/internal/security"
	"github.com/gin-gonic/gin"
)

func Run(ctx context.Context) (result error) {
	settings, err := loadSettings()
	if err != nil {
		return err
	}
	if security.Production() { gin.SetMode(gin.ReleaseMode) }
	resources, err := openStorage(ctx)
	if err != nil {
		return err
	}
	// Run only accepts traffic after schema/index preparation and worker startup.
	var stopWorkers func()
	var closeRealtime func()
	defer func() {
		if closeRealtime != nil {
			closeRealtime()
		}
		if stopWorkers != nil {
			stopWorkers()
		}
		result = errors.Join(result, resources.close())
	}()
	router, err := newRouter()
	if err != nil {
		return err
	}
	closeRealtime = config.Realtime.Close
	listener, err := net.Listen("tcp", settings.address)
	if err != nil {
		return fmt.Errorf("listen %s: %w", settings.address, err)
	}
	defer listener.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	stopWorkers, err = startWorkers()
	if err != nil {
		return err
	}
	stopMetrics:=startTelemetry(ctx,resources,config.Realtime)
 defer stopMetrics()
 server := &http.Server{Addr: settings.address, Handler: router, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	log.Printf("API listening on %s", settings.address)
	return serve(ctx, server, listener)
}
