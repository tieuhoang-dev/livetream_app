package services

import (
	"livesteam_app/internal/audit"
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"livesteam_app/config"
)

const (
	ChatStream = "chat_messages"
	ChatGroup = "chat_workers"
	ChatDeadLetterStream = "chat_messages:dead_letter"
	MaxChatAttempts = 5
	chatClaimIdle = 30*time.Second
)

var ErrChatQueueFull = errors.New("chat_queue_full")
var ErrChatStorageUnavailable = errors.New("chat_storage_unavailable")
var errInvalidChat = errors.New("invalid_chat_message")

type QueueChatInput struct {
	MessageID string
	TempID string
	SenderID uuid.UUID
	ReceiverID uuid.UUID
	Type string
	Content string
	CreatedAt time.Time
}

// Admission checks the actual number of stored entries, including PEL and
// unread entries. Never trim a live stream: that can destroy pending content.
var chatEnqueueScript = redis.NewScript(`
if redis.call("XLEN", KEYS[1]) >= tonumber(ARGV[1])
   or redis.call("XLEN", KEYS[2]) >= tonumber(ARGV[2]) then return 0 end
redis.call("XADD",KEYS[1],"*",unpack(ARGV,3))
return 1
`)

type chatQueue struct {
	redis *redis.Client
	stream,group,dead string
	limits config.ChatQueueLimits
}
func newChatQueue(client *redis.Client,limits config.ChatQueueLimits) chatQueue {
	return chatQueue{redis:client,stream:ChatStream,group:ChatGroup,dead:ChatDeadLetterStream,limits:limits}
}
func validChatInput(in QueueChatInput) bool {
	id,err:=uuid.Parse(in.MessageID)
	if err!=nil||id==uuid.Nil||id.String()!=in.MessageID||in.SenderID==uuid.Nil||in.ReceiverID==uuid.Nil||in.CreatedAt.IsZero()||in.CreatedAt.UnixMilli()<=0{return false}
	if !utf8.ValidString(in.Content)||in.Content==""||len(in.Content)>16000||utf8.RuneCountInString(in.Content)>4000||len(in.TempID)>64||!utf8.ValidString(in.TempID){return false}
	switch in.Type{case "text","message","image","video","voice","file":return true}
	return false
}
func (q chatQueue) enqueue(ctx context.Context,in QueueChatInput) error {
	if !validChatInput(in){return errInvalidChat}
	if q.redis==nil||q.limits.Capacity<1||q.limits.DeadLetterCapacity<1{return ErrChatStorageUnavailable}
	ctx,cancel:=context.WithTimeout(ctx,2*time.Second);defer cancel()
	n,err:=chatEnqueueScript.Run(ctx,q.redis,[]string{q.stream,q.dead},
		q.limits.Capacity,q.limits.DeadLetterCapacity,
		"id",in.MessageID,"temp_id",in.TempID,"sender_id",in.SenderID.String(),"receiver_id",in.ReceiverID.String(),
		"type",in.Type,"content",in.Content,"created_at",in.CreatedAt.UnixMilli()).Int()
	if err!=nil{return ErrChatStorageUnavailable}
	if n==0{audit.Record(audit.QueueFull,audit.Fields{UserID:in.SenderID.String(),Scope:"queue",Status:503});return ErrChatQueueFull}
	if n!=1{return ErrChatStorageUnavailable}
	return nil
}
func PushChatMessage(input QueueChatInput) error {
	return PushChatMessageContext(context.Background(),input)
}
func PushChatMessageContext(ctx context.Context,input QueueChatInput) error {
	limits,err:=config.ReadChatQueueLimits();if err!=nil{return ErrChatStorageUnavailable}
	return newChatQueue(config.RedisClient,limits).enqueue(ctx,input)
}
