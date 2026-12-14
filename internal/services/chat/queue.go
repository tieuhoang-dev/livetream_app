package chat

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/platform/database"
)

const (
	ChatStream = "chat_messages"
	ChatGroup  = "chat_workers"
	BatchSize  = 100
)

type QueueChatInput struct {
	MessageID  string
	TempID     string
	SenderID   uuid.UUID
	ReceiverID uuid.UUID
	Type       string
	Content    string
	CreatedAt  time.Time
}

func PushChatMessage(parent context.Context, input QueueChatInput) error {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()

	_, err := database.RedisClient.XAdd(
		ctx,
		&redis.XAddArgs{
			Stream: ChatStream,
			Values: map[string]interface{}{
				"id":          input.MessageID,
				"temp_id":     input.TempID,
				"sender_id":   input.SenderID.String(),
				"receiver_id": input.ReceiverID.String(),
				"type":        input.Type,
				"content":     input.Content,
				"created_at":  input.CreatedAt.UnixMilli(),
			},
		},
	).Result()

	return err
}
