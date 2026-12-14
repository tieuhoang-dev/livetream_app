package app

import (
	"context"
	"sync"

	"livesteam_app/internal/workers"
)

func startWorkers() (func(), error) {
	ctx, cancel := context.WithCancel(context.Background())
	stopChat, err := workers.StartDirectChatWorkers(ctx, 25)
	if err != nil {
		cancel()
		return nil, err
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); workers.RunLivestreamLifecycle(ctx) }()
	return func() { cancel(); stopChat(); wg.Wait() }, nil
}
