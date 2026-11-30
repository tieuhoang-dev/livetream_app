package services

import (
	"context"
	"errors"
	"livesteam_app/config"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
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

const MaxQueuedChatMessages=10000

var ErrChatQueueFull=errors.New("chat_storage_unavailable")
var enqueueChatScript=redis.NewScript(`
if redis.call("XLEN",KEYS[1])>=tonumber(ARGV[1]) then return 0 end
redis.call("XADD",KEYS[1],"*","id",ARGV[2],"temp_id",ARGV[3],"sender_id",ARGV[4],"receiver_id",ARGV[5],"type",ARGV[6],"content",ARGV[7],"created_at",ARGV[8])
return 1
`)

func PushChatMessage(input QueueChatInput) error {
	ctx,cancel:=context.WithTimeout(context.Background(),2*time.Second);defer cancel()
	if config.RedisClient==nil{return ErrChatQueueFull}
	result,err:=enqueueChatScript.Run(ctx,config.RedisClient,[]string{ChatStream},MaxQueuedChatMessages,input.MessageID,input.TempID,input.SenderID.String(),input.ReceiverID.String(),input.Type,input.Content,input.CreatedAt.UnixMilli()).Int()
	if err!=nil{return err};if result!=1{return ErrChatQueueFull};return nil
}
