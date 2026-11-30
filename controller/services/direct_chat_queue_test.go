package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"livesteam_app/config"
)

func queueFixture(t *testing.T,cap,dead int64)chatQueue{
	t.Helper()
	addr:=os.Getenv("TEST_REDIS_ADDR")
	if addr==""{t.Skip("set TEST_REDIS_ADDR")}
	r:=redis.NewClient(&redis.Options{Addr:addr,ContextTimeoutEnabled:true})
	id:=uuid.NewString()
	q:=chatQueue{redis:r,stream:"test:chat:"+id,group:"workers",dead:"test:chat:"+id+":dead",limits:config.ChatQueueLimits{Capacity:cap,DeadLetterCapacity:dead,Workers:2}}
	t.Cleanup(func(){ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel();r.Del(ctx,q.stream,q.dead);r.Close()})
	if err:=q.ensureGroup(context.Background());err!=nil{t.Fatal(err)}
	return q
}
func chatInput()QueueChatInput{
	return QueueChatInput{MessageID:uuid.NewString(),SenderID:uuid.New(),ReceiverID:uuid.New(),TempID:uuid.NewString(),Type:"text",Content:"hello",CreatedAt:time.Now().UTC().Truncate(time.Millisecond)}
}
func readChat(t *testing.T,q chatQueue,consumer string)redis.XMessage{
	t.Helper()
	ctx,cancel:=context.WithTimeout(context.Background(),3*time.Second);defer cancel()
	streams,err:=q.redis.XReadGroup(ctx,&redis.XReadGroupArgs{Group:q.group,Consumer:consumer,Streams:[]string{q.stream,">"},Count:1,Block:time.Second}).Result()
	if err!=nil||len(streams)!=1||len(streams[0].Messages)!=1{t.Fatal("read queue",err)}
	return streams[0].Messages[0]
}
func claimChat(t *testing.T,q chatQueue,consumer,id string)redis.XMessage{
	t.Helper()
	msgs,_,err:=q.redis.XAutoClaim(context.Background(),&redis.XAutoClaimArgs{Stream:q.stream,Group:q.group,Consumer:consumer,MinIdle:0,Start:id,Count:1}).Result()
	if err!=nil||len(msgs)!=1||msgs[0].ID!=id{t.Fatal("claim queue",err)}
	return msgs[0]
}
func lengthChat(t *testing.T,q chatQueue,key string,want int64){
	t.Helper()
	n,err:=q.redis.XLen(context.Background(),key).Result()
	if err!=nil||n!=want{t.Fatalf("queue length %s = %d want %d: %v",key,n,want,err)}
}
func TestChatInputBounds(t *testing.T){
	q:=newChatQueue(nil,config.ChatQueueLimits{Capacity:1,DeadLetterCapacity:1})
	in:=chatInput()
	if err:=q.enqueue(context.Background(),in);!errors.Is(err,ErrChatStorageUnavailable){t.Fatal("nil Redis",err)}
	for _,content:=range []string{"",strings.Repeat("a",4001),string([]byte{0xff})}{
		in.Content=content
		if err:=q.enqueue(context.Background(),in);!errors.Is(err,errInvalidChat){t.Fatal("invalid content admitted",err)}
	}
	in=chatInput();in.Content=strings.Repeat("😀",4000)
	if !validChatInput(in){t.Fatal("valid Unicode rejected")}
}
func TestChatQueueAtomicBackpressure(t *testing.T){
	q:=queueFixture(t,4,2)
	ctx:=context.Background()
	var ok,full,unexpected atomic.Int32
	var wg sync.WaitGroup
	// A second Redis client models another producer instance.
	r2:=redis.NewClient(&redis.Options{Addr:os.Getenv("TEST_REDIS_ADDR"),ContextTimeoutEnabled:true})
	defer r2.Close()
	other:=q;other.redis=r2
	for i:=0;i<20;i++{wg.Add(1);go func(i int){defer wg.Done();p:=q;if i%2!=0{p=other};err:=p.enqueue(ctx,chatInput());switch{case err==nil:ok.Add(1);case errors.Is(err,ErrChatQueueFull):full.Add(1);default:unexpected.Add(1)}}(i)}
	wg.Wait()
	if ok.Load()!=4||full.Load()!=16||unexpected.Load()!=0{t.Fatal("admission results",ok.Load(),full.Load(),unexpected.Load())}
	msg:=readChat(t,q,"a")
	if err:=q.enqueue(ctx,chatInput());!errors.Is(err,ErrChatQueueFull){t.Fatal("pending entry not counted",err)}
	lengthChat(t,q,q.stream,4)
	if n,err:=q.finish(ctx,"a",msg.ID,"");err!=nil||n!=1{t.Fatal("finish",n,err)}
	if err:=other.enqueue(ctx,chatInput());err!=nil{t.Fatal("freed slot not reusable",err)}
	lengthChat(t,q,q.stream,4)
}
func TestChatQueueRetryAndDeadLetter(t *testing.T){
	q:=queueFixture(t,10,1)
	ctx:=context.Background()
	if err:=q.enqueue(ctx,chatInput());err!=nil{t.Fatal(err)}
	msg:=readChat(t,q,"old")
	msg=claimChat(t,q,"new",msg.ID)
	if n,err:=q.finish(ctx,"old",msg.ID,"");err!=nil||n!=0{t.Fatal("stale owner finished entry",n,err)}
	fail:=func(context.Context,bson.M)error{return errors.New("fixture Mongo outage")}
	for i:=2;i<=MaxChatAttempts;i++{
		if i>2{msg=claimChat(t,q,"new",msg.ID)}
		err:=q.process(ctx,"new",msg,fail)
		if i<MaxChatAttempts{if err==nil{t.Fatal("failed write acknowledged")};lengthChat(t,q,q.stream,1)}else if err!=nil{t.Fatal("DLQ transfer",err)}
	}
	lengthChat(t,q,q.stream,0);lengthChat(t,q,q.dead,1)
	p,err:=q.redis.XPending(ctx,q.stream,q.group).Result()
	if err!=nil||p.Count!=0{t.Fatal("pending not cleared",p,err)}
	rows,err:=q.redis.XRange(ctx,q.dead,"-","+").Result()
	if err!=nil||len(rows)!=1||fmt.Sprint(rows[0].Values["reason"])!="retry_exhausted"||fmt.Sprint(rows[0].Values["content"])!="hello"{t.Fatal("DLQ payload missing",err)}
	if err:=q.enqueue(ctx,chatInput());!errors.Is(err,ErrChatQueueFull){t.Fatal("full DLQ did not backpressure",err)}
	// Legacy poison already in the stream must not disappear when DLQ is full.
	if err:=q.redis.XAdd(ctx,&redis.XAddArgs{Stream:q.stream,Values:map[string]any{"id":"bad"}}).Err();err!=nil{t.Fatal(err)}
	poison:=readChat(t,q,"poison")
	save:=func(context.Context,bson.M)error{t.Fatal("invalid message reached Mongo");return nil}
	if err:=q.process(ctx,"poison",poison,save);err==nil{t.Fatal("full DLQ lost source")}
	lengthChat(t,q,q.stream,1);lengthChat(t,q,q.dead,1)
	if err:=q.redis.XDel(ctx,q.dead,rows[0].ID).Err();err!=nil{t.Fatal(err)}
	if err:=q.process(ctx,"poison",poison,save);err!=nil{t.Fatal(err)}
	lengthChat(t,q,q.stream,0);lengthChat(t,q,q.dead,1)
	rows,err=q.redis.XRange(ctx,q.dead,"-","+").Result()
	if err!=nil||len(rows)!=1||fmt.Sprint(rows[0].Values["reason"])!="invalid_message"{t.Fatal("poison not quarantined",err)}
}
func TestChatPendingRecoveryAndMongoIdempotency(t *testing.T){
	uri:=os.Getenv("TEST_MONGO_URI");if uri==""{t.Skip("set TEST_MONGO_URI")}
	q:=queueFixture(t,10,10)
	ctx,cancel:=context.WithTimeout(context.Background(),15*time.Second);defer cancel()
	client,err:=mongo.Connect(ctx,options.Client().ApplyURI(uri))
	if err!=nil{t.Fatal(err)}
	db:=client.Database("chat_queue_test_"+strings.ReplaceAll(uuid.NewString(),"-",""))
	collection:=db.Collection("chat_logs")
	t.Cleanup(func(){ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel();db.Drop(ctx);client.Disconnect(ctx)})
	in:=chatInput()
	if err=q.enqueue(ctx,in);err!=nil{t.Fatal(err)}
	msg:=readChat(t,q,"crashed")
	doc,err:=redisMessageToMongoDocument(msg)
	if err!=nil{t.Fatal(err)}
	// The original worker saved Mongo but crashed before ACK.
	if err=saveChatDocument(ctx,collection,doc);err!=nil{t.Fatal(err)}
	if _,err=collection.UpdateOne(ctx,bson.M{"_id":in.MessageID},bson.M{"$set":bson.M{"status":"read"}});err!=nil{t.Fatal(err)}
	// Simulate a pending message that has been idle longer than 30s without
	// waiting 30 real seconds. XCLAIM JUSTID does not increase retry count.
	if err=q.redis.Do(ctx,"XCLAIM",q.stream,q.group,"crashed",0,msg.ID,"IDLE",31000,"JUSTID").Err();err!=nil{t.Fatal(err)}
	workerCtx,stop:=context.WithCancel(ctx);done:=make(chan struct{})
	go func(){defer close(done);q.recoverPending(workerCtx,"replacement",func(ctx context.Context,doc bson.M)error{return saveChatDocument(ctx,collection,doc)})}()
	defer func(){stop();<-done}()
	deadline:=time.Now().Add(5*time.Second)
	for{
		n,err:=q.redis.XLen(ctx,q.stream).Result()
		if err!=nil{t.Fatal(err)}
		if n==0{break}
		if time.Now().After(deadline){t.Fatal("pending entry was not recovered")}
		time.Sleep(20*time.Millisecond)
	}
	if n,err:=collection.CountDocuments(ctx,bson.M{"_id":in.MessageID});err!=nil||n!=1{t.Fatal("duplicate message",n,err)}
	var stored bson.M
	if err=collection.FindOne(ctx,bson.M{"_id":in.MessageID}).Decode(&stored);err!=nil||stored["status"]!="read"{t.Fatal("existing status overwritten",err)}
	conflict:=bson.M{}
	for k,v:=range doc{conflict[k]=v};conflict["content"]="different"
	if err=saveChatDocument(ctx,collection,conflict);err==nil{t.Fatal("conflicting ID accepted")}
	lengthChat(t,q,q.dead,0)
}
