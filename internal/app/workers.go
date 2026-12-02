package app

import (
	"context"
	"sync"

	"livesteam_app/controller/services"
	"livesteam_app/config"
	"livesteam_app/internal/session"
)

func startWorkers() (func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	limits, err := config.ReadChatQueueLimits()
	if err != nil { cancel(); return nil,err }
	stopChat, err := services.StartDirectChatWorkers(ctx, limits.Workers)
	if err != nil {
		cancel()
		return nil, err
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); services.RunLivestreamLifecycle(ctx) }()
	go func(){defer wg.Done();session.RunMaintenance(ctx)}()
 go func(){defer wg.Done();services.RunLiveMediaCleanup(ctx)}()
	return func() { cancel(); stopChat(); wg.Wait() }, nil
}
