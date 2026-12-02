package services

import (
 "livesteam_app/internal/observability"
	"livesteam_app/internal/audit"
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"livesteam_app/config"
)

// Only the current pending owner may finish an entry. One atomic operation
// acknowledges and deletes after durable persistence or a successful DLQ move.
// A full DLQ leaves the source pending; no trim or eviction is performed here.
var chatFinishScript = redis.NewScript(`
local p=redis.call("XPENDING",KEYS[1],ARGV[1],ARGV[2],ARGV[2],1)
if #p==0 or p[1][2]~=ARGV[3] then return 0 end
if ARGV[4]~="" then
    if redis.call("XLEN",KEYS[2])>=tonumber(ARGV[5]) then return -1 end
    local rows=redis.call("XRANGE",KEYS[1],ARGV[2],ARGV[2],"COUNT",1)
    if #rows==0 then return -2 end
    local fields=rows[1][2]
    redis.call("XADD",KEYS[2],"*","source_id",ARGV[2],"reason",ARGV[4],
        "deliveries",p[1][4],"failed_at",ARGV[6],unpack(fields))
end
redis.call("XACK",KEYS[1],ARGV[1],ARGV[2])
redis.call("XDEL",KEYS[1],ARGV[2])
return 1
`)

func (q chatQueue) ensureGroup(ctx context.Context) error {
	err:=q.redis.XGroupCreateMkStream(ctx,q.stream,q.group,"0").Err()
	if err!=nil&&!strings.Contains(err.Error(),"BUSYGROUP"){return err}
	return nil
}
func (q chatQueue) finish(ctx context.Context,consumer,id,reason string)(int,error){
	ctx,cancel:=context.WithTimeout(ctx,2*time.Second);defer cancel()
	return chatFinishScript.Run(ctx,q.redis,[]string{q.stream,q.dead},q.group,id,consumer,reason,q.limits.DeadLetterCapacity,time.Now().UTC().UnixMilli()).Int()
}
func (q chatQueue) deliveries(ctx context.Context,id,consumer string)(int64,error){
	ctx,cancel:=context.WithTimeout(ctx,2*time.Second);defer cancel()
	p,err:=q.redis.XPendingExt(ctx,&redis.XPendingExtArgs{Stream:q.stream,Group:q.group,Start:id,End:id,Count:1}).Result()
	if err!=nil{return 0,err}
	if len(p)!=1||p[0].ID!=id||p[0].Consumer!=consumer{return 0,nil}
	return p[0].RetryCount,nil
}

func redisMessageToMongoDocument(message redis.XMessage)(bson.M,error){
	get:=func(key string)string{
		if v,ok:=message.Values[key];ok{return fmt.Sprint(v)}
		return ""
	}
	sender,e1:=uuid.Parse(get("sender_id"))
	receiver,e2:=uuid.Parse(get("receiver_id"))
	ms,e3:=strconv.ParseInt(get("created_at"),10,64)
	in:=QueueChatInput{MessageID:get("id"),TempID:get("temp_id"),SenderID:sender,ReceiverID:receiver,Type:get("type"),Content:get("content"),CreatedAt:time.UnixMilli(ms).UTC()}
	if e1!=nil||e2!=nil||e3!=nil||!validChatInput(in){return nil,errInvalidChat}
	return bson.M{"_id":in.MessageID,"id":in.MessageID,"sender_id":sender.String(),"receiver_id":receiver.String(),"message_type":in.Type,"content":in.Content,"temp_id":in.TempID,"status":"sent","created_at":in.CreatedAt},nil
}

// Mongo's unique _id plus $setOnInsert makes redelivery after an uncertain
// write safe. Match immutable data as well: an ID collision with other data
// cannot silently acknowledge a different message. Status may legitimately change.
func saveChatDocument(ctx context.Context,collection *mongo.Collection,doc bson.M)(result error){
 started:=time.Now();defer func(){observability.Default.Observe("mongo","chat_upsert",observability.Result(result),time.Since(started))}()
	if collection==nil{return ErrChatStorageUnavailable}
	ctx,cancel:=context.WithTimeout(ctx,10*time.Second);defer cancel()
	filter:=bson.M{}
	for _,key:=range []string{"_id","id","sender_id","receiver_id","message_type","content","temp_id","created_at"}{filter[key]=doc[key]}
	_,err:=collection.UpdateOne(ctx,filter,bson.M{"$setOnInsert":doc},options.Update().SetUpsert(true))
	return err
}

type chatSaver func(context.Context,bson.M)error

// process never acknowledges an unsuccessful write. On the last delivery a
// failed item is moved to DLQ, not discarded. A timeout can mean the write
// committed, so DLQ operators must reconcile by message ID before replay.
func (q chatQueue) process(ctx context.Context,consumer string,msg redis.XMessage,save chatSaver)(result error){
 started:=time.Now();defer func(){observability.Default.Observe("worker","chat_delivery_attempt",observability.Result(result),time.Since(started))}()
	attempts,err:=q.deliveries(ctx,msg.ID,consumer)
	if err!=nil||attempts==0{return err}
	doc,err:=redisMessageToMongoDocument(msg)
	reason:=""
	if err!=nil{reason="invalid_message"}else{
		err=save(ctx,doc)
		if ctx.Err()!=nil{return ctx.Err()}
		if err!=nil{
			if attempts<MaxChatAttempts{return errors.New("chat persistence retry pending")}
			reason="retry_exhausted"
		}
	}
	n,err:=q.finish(ctx,consumer,msg.ID,reason)
	if err!=nil{return err}
	if n<0{return errors.New("chat dead letter capacity or source unavailable")}
	if n==1&&reason!=""{audit.Record(audit.DeadLetter,audit.Fields{Scope:reason})}
	return nil
}

var chatConsumerCleanup = redis.NewScript(`
local p=redis.call("XPENDING",KEYS[1],ARGV[1],"-","+",1,ARGV[2])
if #p~=0 then return 0 end
return redis.call("XGROUP","DELCONSUMER",KEYS[1],ARGV[1],ARGV[2])
`)
func (q chatQueue) cleanupConsumer(consumer string){
	ctx,cancel:=context.WithTimeout(context.Background(),2*time.Second);defer cancel()
	_ = chatConsumerCleanup.Run(ctx,q.redis,[]string{q.stream},q.group,consumer).Err()
}
func waitChat(ctx context.Context,d time.Duration)bool{
	timer:=time.NewTimer(d);defer timer.Stop()
	select{case <-ctx.Done():return false;case <-timer.C:return true}
}

// Rate-limit operational error messages per worker, without logging content.
type chatErrorLog struct{last time.Time}
func (l *chatErrorLog) report(){
	if time.Since(l.last)>=time.Minute{log.Print("direct chat queue processing delayed; inspect pending and dead letter counts");l.last=time.Now()}
}

func (q chatQueue) readWorker(ctx context.Context,consumer string,save chatSaver){
	defer q.cleanupConsumer(consumer)
	var reporter chatErrorLog
	for ctx.Err()==nil{
		streams,err:=q.redis.XReadGroup(ctx,&redis.XReadGroupArgs{Group:q.group,Consumer:consumer,Streams:[]string{q.stream,">"},Count:1,Block:time.Second}).Result()
		if ctx.Err()!=nil{return}
		if err==redis.Nil{continue}
		if err!=nil{reporter.report();if !waitChat(ctx,time.Second){return};continue}
		for _,stream:=range streams{
			for _,msg:=range stream.Messages{if err:=q.process(ctx,consumer,msg,save);err!=nil{reporter.report()}}
		}
	}
}

// One reclaim loop per instance, independent of new traffic. Unique consumer
// names across restarts/instances and a 30s idle threshold (longer than normal
// persistence timeout) prevent immediate stealing of in-flight work.
func (q chatQueue) recoverPending(ctx context.Context,consumer string,save chatSaver){
	defer q.cleanupConsumer(consumer)
	cursor:="0-0"
	var reporter chatErrorLog
	for ctx.Err()==nil{
		claimCtx,cancel:=context.WithTimeout(ctx,2*time.Second)
		msgs,next,err:=q.redis.XAutoClaim(claimCtx,&redis.XAutoClaimArgs{Stream:q.stream,Group:q.group,Consumer:consumer,MinIdle:chatClaimIdle,Start:cursor,Count:1}).Result()
		cancel()
		if err!=nil{
			if ctx.Err()!=nil{return}
			reporter.report();cursor="0-0";if !waitChat(ctx,time.Second){return};continue
		}
		cursor=next
		if cursor==""{cursor="0-0"}
		for _,msg:=range msgs{if err:=q.process(ctx,consumer,msg,save);err!=nil{reporter.report()}}
		if len(msgs)==0||cursor=="0-0"{if !waitChat(ctx,time.Second){return}}
	}
}

// StartDirectChatWorkers owns all goroutines and joins them before storage closes.
func StartDirectChatWorkers(parent context.Context,workerCount int)(func(),error){
	if workerCount<1||workerCount>32||config.RedisClient==nil||config.ChatCollection==nil{return nil,errors.New("invalid chat worker configuration")}
	limits,err:=config.ReadChatQueueLimits();if err!=nil{return nil,err}
	q:=newChatQueue(config.RedisClient,limits)
	collection:=config.ChatCollection
	save:=func(ctx context.Context,doc bson.M)error{return saveChatDocument(ctx,collection,doc)}
	ctx,cancel:=context.WithCancel(parent)
	groupCtx,stopGroup:=context.WithTimeout(ctx,5*time.Second)
	err=q.ensureGroup(groupCtx);stopGroup()
	if err!=nil{cancel();return nil,fmt.Errorf("create chat consumer group: %w",err)}
	instance:=uuid.NewString()
	var wg sync.WaitGroup
	for i:=0;i<workerCount;i++{
		wg.Add(1)
		go func(i int){defer wg.Done();q.readWorker(ctx,fmt.Sprintf("%s-worker-%d",instance,i),save)}(i)
	}
	wg.Add(1)
	go func(){defer wg.Done();q.recoverPending(ctx,instance+"-recover",save)}()
	log.Printf("Started %d direct chat workers and pending recovery",workerCount)
	return func(){cancel();wg.Wait()},nil
}
