package wslease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/realtime"
)

// Each ZSET member is a unique connection, scored by its lease deadline.
// All keys share a hash tag. Admission/promotion checks every scope before
// changing any membership. Renewal only extends existing, unexpired members.
var leaseScript = redis.NewScript(`
local op = ARGV[1]
local id = ARGV[2]
local ttl = tonumber(ARGV[3])
if op == "release" then
    for i = 1, #KEYS do redis.call("ZREM", KEYS[i], id) end
    return 1
end
local t = redis.call("TIME")
local now = t[1] * 1000 + math.floor(t[2] / 1000)
for i = 1, #KEYS do
    redis.call("ZREMRANGEBYSCORE", KEYS[i], "-inf", now)
end
local required = tonumber(ARGV[4])
for i = 1, #KEYS do
    local exists = redis.call("ZSCORE", KEYS[i], id)
    if i <= required then
        if not exists then return -1 end
    elseif not exists and redis.call("ZCARD", KEYS[i]) >= tonumber(ARGV[4+i]) then
        return 0
    end
end
for i = 1, #KEYS do
    redis.call("ZADD", KEYS[i], now+ttl, id)
    redis.call("PEXPIRE", KEYS[i], ttl)
end
return 1
`)

type Manager struct {
	client *redis.Client
	limits Limits
	prefix string
	ttl time.Duration
}

func New(client *redis.Client, limits Limits) *Manager {
	return &Manager{client:client,limits:limits,prefix:"auth:{ws-connections}:",ttl:TTL}
}

func unavailable() error { return realtime.Fail("ws_connection_lease_unavailable",503) }
func denied() error { return realtime.Fail("ws_connection_limit",429) }

func ipScope(raw string)(string,error){
	ip,err:=netip.ParseAddr(raw)
	if err!=nil{return "",unavailable()}
	ip=ip.Unmap().WithZone("")
	if ip.Is6(){return netip.PrefixFrom(ip,64).Masked().String(),nil}
	return ip.String(),nil
}
func digest(raw string)string{
	h:=sha256.Sum256([]byte(raw));return hex.EncodeToString(h[:])
}
func validID(raw string)bool{
	id,err:=uuid.Parse(raw);return err==nil&&id!=uuid.Nil&&id.String()==raw
}

type lease struct {
	manager *Manager
	id string
	mu sync.Mutex
	keys []string
	released bool
	deadline atomic.Pointer[time.Time]
}
func (l *lease) Valid()bool{
	d:=l.deadline.Load()
	return d!=nil&&time.Now().Before(*d)
}
func (l *lease) run(ctx context.Context,op string,keys []string,required int,limits []int)error{
	if l.manager.client==nil{return unavailable()}
	start:=time.Now()
	ctx,cancel:=context.WithTimeout(ctx,OperationTimeout);defer cancel()
	args:=[]any{op,l.id,l.manager.ttl.Milliseconds(),required}
	for _,limit:=range limits{args=append(args,limit)}
	n,err:=leaseScript.Run(ctx,l.manager.client,keys,args...).Int()
	if err!=nil{return unavailable()}
	if n==0{return denied()}
	if n!=1{return unavailable()}
	if op!="release"{
		// Local monotonic deadline is conservatively earlier than Redis expiry.
		d:=start.Add(l.manager.ttl-l.manager.ttl/10)
		if !time.Now().Before(d){return unavailable()}
		l.deadline.Store(&d)
	}
	return nil
}
func (m *Manager) Admit(ctx context.Context,ip string)(realtime.ConnectionLease,error){
	scope,err:=ipScope(ip);if err!=nil{return nil,err}
	if m.client==nil||m.limits.IP<1||m.limits.User<1||m.limits.Session<1||m.limits.Global<1{return nil,unavailable()}
	l:=&lease{manager:m,id:uuid.NewString(),keys:[]string{m.prefix+"global",m.prefix+"ip:"+digest(scope)}}
	if err=l.run(ctx,"acquire",l.keys,0,[]int{m.limits.Global,m.limits.IP});err!=nil{
		// A timed-out command may have committed. Unique ID cannot consume another
		// connection's slot; TTL is the fallback if cleanup cannot reach Redis.
		l.Release()
		return nil,err
	}
	return l,nil
}

func (l *lease) Promote(ctx context.Context,identity realtime.Identity)error{
	l.mu.Lock();defer l.mu.Unlock()
	if l.released||!l.Valid()||len(l.keys)!=2||!validID(identity.ID)||!validID(identity.SessionID){return unavailable()}
	keys:=append(append([]string(nil),l.keys...),l.manager.prefix+"user:"+identity.ID,l.manager.prefix+"session:"+identity.SessionID)
	err:=l.run(ctx,"promote",keys,2,[]int{0,0,l.manager.limits.User,l.manager.limits.Session})
	if err==nil{l.keys=keys;return nil}
	// On an ambiguous failure remember all candidate keys so Release can clean
	// them. Never allow an unauthenticated connection to continue in this case.
	if e,ok:=err.(*realtime.Error);!ok||e.Status!=429{
		l.keys=keys
		l.deadline.Store(nil)
	}
	return err
}
func (l *lease) Renew(ctx context.Context)error{
	l.mu.Lock();defer l.mu.Unlock()
	if l.released||!l.Valid(){return unavailable()}
	err:=l.run(ctx,"renew",l.keys,len(l.keys),nil)
	if err!=nil{l.deadline.Store(nil)}
	return err
}
func (l *lease) Release(){
	l.mu.Lock();defer l.mu.Unlock()
	if l.released{return}
	l.released=true
	l.deadline.Store(nil)
	_ = l.run(context.Background(),"release",l.keys,0,nil)
}
