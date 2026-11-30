package config

import (
	"context"
	"crypto/tls"
	"strings"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
)

var RedisClient *redis.Client

func ConnectRedis(ctx context.Context) error {
	options := &redis.Options{
		// Read after main loads .env, rather than during package initialization.
		Addr:     os.Getenv("REDIS_ADDR"),
		Password: os.Getenv("REDIS_PASSWORD"),
		DB:       0,
		// 50 chat workers use blocking XREADGROUP connections.
		PoolSize: 100,
		ContextTimeoutEnabled:true,
	}
	if strings.EqualFold(os.Getenv("REDIS_TLS"),"true"){
		if options.Addr==""{return fmt.Errorf("REDIS_ADDR required for TLS")}
		options.TLSConfig=&tls.Config{MinVersion:tls.VersionTLS12}
	}
	client:=redis.NewClient(options)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		client.Close()
		return err
	}

	RedisClient = client
	log.Println("Redis connected")
	return nil
}
