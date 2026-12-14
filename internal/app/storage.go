package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/mongo"
	"livesteam_app/internal/migrations"
	"livesteam_app/internal/platform/database"
)

// storage owns only the connections opened by this application instance.
type storage struct {
	sql   *sql.DB
	mongo *mongo.Client
	redis *redis.Client
}

func openStorage(ctx context.Context) (_ *storage, result error) {
	s := &storage{}
	defer func() {
		if result != nil {
			result = errors.Join(result, s.close())
		}
	}()
	if err := database.ConnectDatabase(ctx); err != nil {
		return nil, fmt.Errorf("connect MySQL: %w", err)
	}
	s.sql, result = database.DB.DB()
	if result != nil {
		return nil, result
	}
	if err := migrations.MigrateAll(database.DB.WithContext(ctx)); err != nil {
		return nil, fmt.Errorf("migrate MySQL: %w", err)
	}
	if err := database.ConnectMongoDB(ctx); err != nil {
		return nil, fmt.Errorf("connect MongoDB: %w", err)
	}
	s.mongo = database.ChatCollection.Database().Client()
	migrationCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	err := migrations.MigrateLegacyLivestreamComments(migrationCtx, database.DB, database.ChatCollection)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("migrate legacy comments: %w", err)
	}
	if err := database.EnsureMongoIndexes(ctx); err != nil {
		return nil, fmt.Errorf("ensure MongoDB indexes: %w", err)
	}
	if err := database.ConnectRedis(ctx); err != nil {
		return nil, fmt.Errorf("connect Redis: %w", err)
	}
	s.redis = database.RedisClient
	return s, nil
}

func (s *storage) close() error {
	var result error
	if s.redis != nil {
		result = errors.Join(result, s.redis.Close())
		if database.RedisClient == s.redis {
			database.RedisClient = nil
		}
	}
	if s.mongo != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		result = errors.Join(result, s.mongo.Disconnect(ctx))
		cancel()
		if database.ChatCollection != nil && database.ChatCollection.Database().Client() == s.mongo {
			database.ChatCollection = nil
		}
	}
	if s.sql != nil {
		result = errors.Join(result, s.sql.Close())
		if database.DB != nil {
			current, _ := database.DB.DB()
			if current == s.sql {
				database.DB = nil
			}
		}
	}
	return result
}
