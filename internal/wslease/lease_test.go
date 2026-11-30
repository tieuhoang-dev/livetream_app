package wslease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/realtime"
)

func status(err error) int {
	if err==nil{return 0}
	var e *realtime.Error
	if errors.As(err,&e){return e.Status}
	return 500
}

func TestConnectionLimitConfiguration(t *testing.T){
	for _,key:=range []string{"WS_CONNECTION_IP_LIMIT","WS_CONNECTION_USER_LIMIT","WS_CONNECTION_SESSION_LIMIT","WS_CONNECTION_GLOBAL_LIMIT"}{t.Setenv(key,"")}
	got,err:=FromEnv()
	if err!=nil||got!=(Limits{10,5,3,1000}){t.Fatal(got,err)}
	t.Setenv("WS_CONNECTION_GLOBAL_LIMIT","42")
	if got,err=FromEnv();err!=nil||got.Global!=42{t.Fatal(got,err)}
	for _,raw:=range []string{"0","-1","100001","NaN","1.5"}{
		t.Setenv("WS_CONNECTION_IP_LIMIT",raw)
		if _,err:=FromEnv();err==nil{t.Fatal("accepted invalid limit",raw)}
	}
}
func TestConnectionIPScopeAndUnavailable(t *testing.T){
	for _,tc:=range []struct{raw,want string}{
		{"192.0.2.1","192.0.2.1"},{"::ffff:192.0.2.1","192.0.2.1"},
		{"2001:db8:1:2::1","2001:db8:1:2::/64"},{"2001:db8:1:2::2","2001:db8:1:2::/64"},
	}{
		s,err:=ipScope(tc.raw);if err!=nil||s!=tc.want{t.Fatal(tc.raw,s,err)}
	}
	if _,err:=ipScope("bad");status(err)!=503{t.Fatal("invalid IP accepted")}
	if _,err:=New(nil,Limits{10,5,3,1000}).Admit(context.Background(),"127.0.0.1");status(err)!=503{t.Fatal("missing Redis accepted")}
}

func fixture(t *testing.T,limits Limits)(*Manager,*Manager){
	t.Helper()
	addr:=os.Getenv("TEST_REDIS_ADDR");if addr==""{t.Skip("set TEST_REDIS_ADDR")}
	a:=redis.NewClient(&redis.Options{Addr:addr,ContextTimeoutEnabled:true})
	b:=redis.NewClient(&redis.Options{Addr:addr,ContextTimeoutEnabled:true})
	t.Cleanup(func(){a.Close();b.Close()})
	if err:=a.Ping(context.Background()).Err();err!=nil{t.Fatal(err)}
	m,n:=New(a,limits),New(b,limits)
	m.prefix="test:"+uuid.NewString()+":{ws-connections}:"
	n.prefix=m.prefix
	t.Cleanup(func(){
		ctx:=context.Background()
		// Only this test's UUID namespace, never the production keys.
		iter:=a.Scan(ctx,0,m.prefix+"*",100).Iterator()
		var keys []string
		for iter.Next(ctx){keys=append(keys,iter.Val())}
		if len(keys)>0{a.Del(ctx,keys...)}
	})
	return m,n
}

func TestDistributedConnectionLeaseRedis(t *testing.T){
	ctx:=context.Background()
	m,n:=fixture(t,Limits{4,2,1,6})
	admit:=func(m *Manager,ip string)realtime.ConnectionLease{
		t.Helper();l,err:=m.Admit(ctx,ip);if err!=nil{t.Fatal(err)}
		t.Cleanup(l.Release);return l
	}
	assert:=func(err error,want int){t.Helper();if status(err)!=want{t.Fatalf("status=%d want=%d: %v",status(err),want,err)}}
	var accepted,denied,failed atomic.Int32
	var wg sync.WaitGroup
	var mu sync.Mutex
	var leases []realtime.ConnectionLease
	for i:=0;i<20;i++{
		wg.Add(1)
		go func(i int){
			defer wg.Done()
			manager:=m;if i%2==1{manager=n}
			l,err:=manager.Admit(ctx,"2001:db8:1:2::"+fmt.Sprintf("%x",i+1))
			switch status(err){
			case 0:accepted.Add(1);mu.Lock();leases=append(leases,l);mu.Unlock()
			case 429:denied.Add(1)
			default:failed.Add(1)
			}
		}(i)
	}
	wg.Wait()
	for _,l:=range leases{t.Cleanup(l.Release)}
	if accepted.Load()!=4||denied.Load()!=16||failed.Load()!=0{t.Fatal("distributed IP quota failed",accepted.Load(),denied.Load(),failed.Load())}
	extra:=admit(m,"192.0.2.1")
	last:=admit(n,"192.0.2.2")
	_,err:=m.Admit(ctx,"192.0.2.3");assert(err,429)
	if count,err:=m.client.ZCard(ctx,m.prefix+"global").Result();err!=nil||count!=6{t.Fatal("global quota exceeded",count,err)}
	user:=uuid.NewString()
	sid:=uuid.NewString()
	first:=realtime.Identity{ID:user,SessionID:sid}
	second:=realtime.Identity{ID:user,SessionID:uuid.NewString()}
	assert(leases[0].Promote(ctx,first),0)
	assert(leases[1].Promote(ctx,first),429)
	assert(leases[1].Promote(ctx,second),0)
	assert(leases[2].Promote(ctx,realtime.Identity{ID:user,SessionID:uuid.NewString()}),429)
	if count,err:=m.client.ZCard(ctx,m.prefix+"user:"+user).Result();err!=nil||count!=2{t.Fatal("failed promotion consumed user slot",count,err)}
	assert(leases[0].Renew(ctx),0)
	leases[0].Release();leases[0].Release()
	assert(leases[2].Promote(ctx,first),0)
	assert(leases[0].Renew(ctx),503)
	extra.Release();last.Release()
	// A different IP can now join even though the original IP was saturated.
	admit(n,"192.0.2.3")
}

func TestConnectionLeaseExpiryAndLoss(t *testing.T){
	m,n:=fixture(t,Limits{1,1,1,1})
	m.ttl=350*time.Millisecond;n.ttl=m.ttl
	ctx:=context.Background()
	old,err:=m.Admit(ctx,"192.0.2.1");if err!=nil{t.Fatal(err)}
	t.Cleanup(old.Release)
	time.Sleep(450*time.Millisecond)
	if old.Valid()||status(old.Renew(ctx))!=503{t.Fatal("expired lease renewed")}
	next,err:=n.Admit(ctx,"192.0.2.1");if err!=nil{t.Fatal("crashed connection kept slot",err)}
	t.Cleanup(next.Release)
	old.Release()
	if err=next.Renew(ctx);err!=nil{t.Fatal("old release removed new lease",err)}
	// Simulate loss of shared Redis state; renewal may not recreate the member.
	if err=m.client.Del(ctx,m.prefix+"global").Err();err!=nil{t.Fatal(err)}
	if status(next.Renew(ctx))!=503||next.Valid(){t.Fatal("lost lease remained valid")}
	if n,err:=m.client.Exists(ctx,m.prefix+"global").Result();err!=nil||n!=0{t.Fatal("renewal recreated lost lease",n,err)}
}

func TestWebSocketLeaseLifecycle(t *testing.T){
	t.Setenv("APP_ENV","test")
	t.Setenv("SESSION_ALLOWED_ORIGINS","")
	m,n:=fixture(t,Limits{2,1,1,3})
	ctx:=context.Background()
	user,sid:=uuid.NewString(),uuid.NewString()
	auth:=func(context.Context,string)(realtime.Identity,error){
		return realtime.Identity{ID:user,SessionID:sid,ExpiresAt:time.Now().Add(time.Minute)},nil
	}
	a:=realtime.NewWithConnectionLimiter(auth,nil,m.Admit,100*time.Millisecond)
	b:=realtime.NewWithConnectionLimiter(auth,nil,n.Admit,100*time.Millisecond)
	for _,hub:=range []*realtime.Service{a,b}{
		hub.Register("private",func(_ context.Context,c *realtime.Client,_ realtime.Request)(any,error){
			if c.Identity().ID==""{return nil,realtime.Fail("unauthorized",401)}
			return "ok",nil
		})
	}
	sa,sb:=httptest.NewServer(a),httptest.NewServer(b)
	defer sa.Close();defer sb.Close();defer a.Close();defer b.Close()
	waitCount:=func(want int64){
		t.Helper();deadline:=time.Now().Add(3*time.Second)
		for{
			count,err:=m.client.ZCard(ctx,m.prefix+"global").Result()
			if err==nil&&count==want{return}
			if time.Now().After(deadline){t.Fatalf("global slots=%d want=%d err=%v",count,want,err)}
			time.Sleep(10*time.Millisecond)
		}
	}
	// A non-upgrade request must release its reservation.
	res,err:=http.Get(sa.URL);if err!=nil{t.Fatal(err)};res.Body.Close()
	if res.StatusCode!=400{t.Fatal("expected invalid upgrade",res.StatusCode)}
	waitCount(0)
	dial:=func(url string,want int)*websocket.Conn{
		t.Helper()
		conn,res,err:=websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(url,"http"),nil)
		if want==101{
			if err!=nil{t.Fatal(err)}
			t.Cleanup(func(){conn.Close()});return conn
		}
		if conn!=nil{conn.Close();t.Fatal("quota allowed upgrade")}
		if res==nil||res.StatusCode!=want{t.Fatal("unexpected handshake response",err,res)}
		res.Body.Close();return nil
	}
	command:=func(conn *websocket.Conn,kind string,want int){
		t.Helper()
		payload,_:=json.Marshal(map[string]string{"token":"fixture"})
		if err:=conn.WriteJSON(realtime.Request{Type:kind,RequestID:kind,Payload:payload});err!=nil{t.Fatal(err)}
		conn.SetReadDeadline(time.Now().Add(2*time.Second))
		var p realtime.Packet
		if err:=conn.ReadJSON(&p);err!=nil||p.Status!=want{t.Fatal(kind,p,err)}
	}
	first,second:=dial(sa.URL,101),dial(sb.URL,101)
	dial(sa.URL,429)
	command(first,"authenticate",0)
	command(second,"authenticate",429)
	command(second,"private",401)
	first.Close();waitCount(1)
	command(second,"authenticate",0)
	command(second,"private",0)
	b.RevokeSession(sid);waitCount(0)
	idle:=dial(sa.URL,101)
	// Drop the membership. Even an idle socket must close on renewal failure.
	if err=m.client.Del(ctx,m.prefix+"global").Err();err!=nil{t.Fatal(err)}
	idle.SetReadDeadline(time.Now().Add(2*time.Second))
	if _,_,err=idle.ReadMessage();err==nil{t.Fatal("idle socket survived lease loss")}else if e,ok:=err.(interface{Timeout()bool});ok&&e.Timeout(){t.Fatal("lease loss was not detected")}
	waitCount(0)
	dial(sb.URL,101)
	b.Close();waitCount(0)
}
