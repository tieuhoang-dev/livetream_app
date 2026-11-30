package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestOTPIssuanceIPScope(t *testing.T) {
	for _,tc:=range []struct{raw,want string}{
		{"","internal"},{"192.0.2.1","192.0.2.1"},{"::ffff:192.0.2.1","192.0.2.1"},
		{"2001:db8:1:2::a","2001:db8:1:2::/64"},{"2001:db8:1:2::b","2001:db8:1:2::/64"},
	}{
		got,err:=otpIPScope(tc.raw);if err!=nil||got!=tc.want{t.Fatalf("scope %q: %q %v",tc.raw,got,err)}
	}
	if _,err:=otpIPScope("bad");!errors.Is(err,ErrAccountLimiterUnavailable){t.Fatal("invalid IP accepted")}
	if err:=reserveIssuance(context.Background(),nil,nil,100);!errors.Is(err,ErrAccountLimiterUnavailable){t.Fatal("missing Redis did not fail closed")}
}

func TestOTPIssuanceRollingRedis(t *testing.T){
	addr:=os.Getenv("TEST_REDIS_ADDR");if addr==""{t.Skip("set TEST_REDIS_ADDR")}
	ctx,cancel:=context.WithTimeout(context.Background(),20*time.Second);defer cancel()
	rdb:=redis.NewClient(&redis.Options{Addr:addr});defer rdb.Close()
	if err:=rdb.Ping(ctx).Err();err!=nil{t.Fatal(err)}
	prefix:="test:"+uuid.NewString()
	allKeys:=map[string]bool{}
	keys:=func(scope,email,ip string)[]string{
		k:=otpIssuanceKeys(prefix+":"+scope,email,ip)
		for _,v:=range k{allKeys[v]=true};return k
	}
	t.Cleanup(func(){
		list:=[]string{};for k:=range allKeys{list=append(list,k)}
		c:=redis.NewClient(&redis.Options{Addr:addr});defer c.Close()
		c.Del(context.Background(),list...)
	})
	allow:=func(k []string,limit int){t.Helper();if err:=reserveIssuance(ctx,rdb,k,limit);err!=nil{t.Fatal(err)}}
	deny:=func(k []string,limit int){t.Helper();if err:=reserveIssuance(ctx,rdb,k,limit);!errors.Is(err,ErrOTPIssuanceLimit){t.Fatalf("expected quota denial: %v",err)}}
	k:=keys("email","alice","ip")
	var passed,denied,failed atomic.Int32
	var wg sync.WaitGroup
	for i:=0;i<20;i++{wg.Add(1);go func(){defer wg.Done();e:=reserveIssuance(ctx,rdb,k,100);switch{case e==nil:passed.Add(1);case errors.Is(e,ErrOTPIssuanceLimit):denied.Add(1);default:failed.Add(1)}}()}
	wg.Wait()
	if passed.Load()!=5||denied.Load()!=15||failed.Load()!=0{t.Fatalf("rolling concurrent admission: %d %d %d",passed.Load(),denied.Load(),failed.Load())}
	for _,key:=range k{if n,err:=rdb.ZCard(ctx,key).Result();err!=nil||n!=5{t.Fatal("partial or excessive quota charge",n,err)}}
	// Age only the short window, preserving the daily counter.
	if err:=rdb.Del(ctx,k[0],k[2]).Err();err!=nil{t.Fatal(err)}
	for i:=0;i<5;i++{allow(k,100)}
	if err:=rdb.Del(ctx,k[0],k[2]).Err();err!=nil{t.Fatal(err)}
	deny(k,100)
	if n,err:=rdb.ZCard(ctx,k[3]).Result();err!=nil||n!=10{t.Fatal("rejected request consumed global quota",n,err)}
	allow(keys("email","bob","ip"),100)
	// An old member is removed using Redis TIME, not a calendar boundary.
	now,err:=rdb.Time(ctx).Result();if err!=nil{t.Fatal(err)}
	expired:=keys("expiry","alice","ip")
	for i:=0;i<5;i++{if err:=rdb.ZAdd(ctx,expired[0],redis.Z{Score:float64(now.Add(-time.Hour-time.Second).UnixMilli()),Member:fmt.Sprint(i)}).Err();err!=nil{t.Fatal(err)}}
	allow(expired,100)
	if n,err:=rdb.ZCard(ctx,expired[0]).Result();err!=nil||n!=1{t.Fatal("old entries not pruned",n,err)}
	for i:=0;i<30;i++{allow(keys("ip",fmt.Sprint(i),"same"),100)}
	deny(keys("ip","new","same"),100)
	allow(keys("ip","new","other"),100)
	for i:=0;i<3;i++{allow(keys("global",fmt.Sprint(i),fmt.Sprint(i)),3)}
	deny(keys("global","new","new"),3)
	if ttl,err:=rdb.PTTL(ctx,k[1]).Result();err!=nil||ttl<=0||ttl>24*time.Hour{t.Fatal("daily retention invalid",ttl,err)}
}
