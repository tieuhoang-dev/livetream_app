package services

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestChatQueueBackpressure(t *testing.T){
	addr:=os.Getenv("TEST_REDIS_ADDR");if addr==""{t.Skip("set TEST_REDIS_ADDR")}
	ctx:=context.Background();client:=redis.NewClient(&redis.Options{Addr:addr});defer client.Close()
	key:="chat:queue:test:"+uuid.NewString();defer client.Del(ctx,key)
	var accepted,denied,failed atomic.Int32
	var wg sync.WaitGroup
	for i:=0;i<12;i++{wg.Add(1);go func(){defer wg.Done();v,e:=enqueueChatScript.Run(ctx,client,[]string{key},3,uuid.NewString(),"temp","sender","receiver","text","hello",123).Int();switch{case e!=nil:failed.Add(1);case v==1:accepted.Add(1);case v==0:denied.Add(1);default:failed.Add(1)}}()}
	wg.Wait()
	if accepted.Load()!=3||denied.Load()!=9||failed.Load()!=0{t.Fatalf("queue outcomes %d %d %d",accepted.Load(),denied.Load(),failed.Load())}
	rows,err:=client.XRange(ctx,key,"-","+").Result();if err!=nil||len(rows)!=3{t.Fatalf("accepted messages were lost: %d %v",len(rows),err)}
	if err:=client.XDel(ctx,key,rows[0].ID).Err();err!=nil{t.Fatal(err)}
	if v,e:=enqueueChatScript.Run(ctx,client,[]string{key},3,uuid.NewString(),"temp","sender","receiver","text","hello",123).Int();e!=nil||v!=1{t.Fatal("queue did not reopen",e)}
}
