//go:build loadhttp && loadws

package app

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "net"
 "net/http"
 "net/http/httptest"
 "net/url"
 "os"
 "strconv"
 "strings"
 "sync"
 "testing"
 "time"

 "github.com/gin-gonic/gin"
 driver "github.com/go-sql-driver/mysql"
 "github.com/google/uuid"
 "github.com/gorilla/websocket"
 "go.mongodb.org/mongo-driver/bson"
 "gorm.io/gorm/logger"
 "livesteam_app/config"
 "livesteam_app/controller/services"
 "livesteam_app/models"
 "livesteam_app/utils"
)

type wsLoadPacket struct {
 Type string `json:"type"`
 RequestID string `json:"request_id"`
 Event string `json:"event"`
 Error string `json:"error"`
 Status int `json:"status"`
 Data json.RawMessage `json:"data"`
}
type wsLoadPeer struct{
 id int
 conn *websocket.Conn
 replies chan wsLoadPacket
 done chan struct{}
}
type wsLoadEvent struct{
 TempID string `json:"temp_id"`
 Content string `json:"content"`
 ID json.RawMessage `json:"id"`
}
type wsLoadRecord struct{
 start time.Time
 accepted bool
 messageID string
 events map[int]time.Duration
 eventIDs map[int]string
 duplicates int
 wrong int
}
type wsLoadTracker struct{
 mu sync.Mutex
 records map[string]*wsLoadRecord
 mode string
}
func (tr *wsLoadTracker) begin(key string){
 tr.mu.Lock();defer tr.mu.Unlock()
 tr.records[key]=&wsLoadRecord{start:time.Now(),events:map[int]time.Duration{},eventIDs:map[int]string{}}
}
func (tr *wsLoadTracker) accept(key,id string){
 tr.mu.Lock();defer tr.mu.Unlock()
 r:=tr.records[key];r.accepted=true;r.messageID=id
}
func (tr *wsLoadTracker) event(peer int,p wsLoadPacket){
 if p.Event!="message.queued"&&p.Event!="comment.created"{return}
 var e wsLoadEvent
 if json.Unmarshal(p.Data,&e)!=nil{return}
 key:=e.TempID;if p.Event=="comment.created"{key=e.Content}
 tr.mu.Lock();defer tr.mu.Unlock()
 r:=tr.records[key];if r==nil{return}
 // Chat sender i targets receiver i+128; comments fan out to peers 128..143.
 if tr.mode=="chat"{
  parts:=strings.Split(key,"-");i,err:=strconv.Atoi(parts[len(parts)-1])
  if err!=nil||peer!=128+i%128{r.wrong++;return}
 }else if tr.mode=="comments"{
  if peer<128||peer>=144{r.wrong++;return}
 }else{return}
 if _,ok:=r.events[peer];ok{r.duplicates++;return}
 r.events[peer]=time.Since(r.start)
 r.eventIDs[peer]=strings.Trim(string(e.ID),"\"")
}
type wsLoadDelivery struct{
 Accepted int `json:"accepted"`
 Expected int `json:"expected_events"`
 Received int `json:"received_events"`
 Missing int `json:"missing_events"`
 Duplicate int `json:"duplicate_events"`
 Wrong int `json:"wrong_recipient_events"`
 IDMismatch int `json:"event_id_mismatches"`
 UnacknowledgedEvents int `json:"events_for_unacknowledged_requests"`
 Latency loadLatency `json:"event_latency"`
}
func (tr *wsLoadTracker) snapshot(fanout int)(wsLoadDelivery,map[string]string){
 tr.mu.Lock();defer tr.mu.Unlock()
 d:=wsLoadDelivery{};ids:=map[string]string{};var elapsed []time.Duration
 for k,r:=range tr.records{
  d.Duplicate+=r.duplicates;d.Wrong+=r.wrong
  if !r.accepted{d.UnacknowledgedEvents+=len(r.events);continue}
  ids[k]=r.messageID;d.Accepted++;d.Expected+=fanout;d.Received+=len(r.events)
  for peer,v:=range r.events{elapsed=append(elapsed,v);if r.eventIDs[peer]!=r.messageID{d.IDMismatch++}}
 }
 d.Missing=max(0,d.Expected-d.Received);d.Latency=loadPercentiles(elapsed)
 return d,ids
}
func (tr *wsLoadTracker) reset(){tr.mu.Lock();defer tr.mu.Unlock();tr.records=map[string]*wsLoadRecord{}}
func dialWSLoad(ctx context.Context,endpoint string,index int,token string,tr *wsLoadTracker)(*wsLoadPeer,int,error){
 d:=websocket.Dialer{HandshakeTimeout:3*time.Second}
 headers:=http.Header{}
 headers.Set("X-Forwarded-For",fmt.Sprintf("198.19.%d.%d",index/254,index%254+1))
 conn,res,e:=d.DialContext(ctx,endpoint,headers)
 if e!=nil{
  status:=0;if res!=nil{status=res.StatusCode;if res.Body!=nil{res.Body.Close()}}
  return nil,status,e
 }
 p:=&wsLoadPeer{id:index,conn:conn,replies:make(chan wsLoadPacket,8),done:make(chan struct{})}
 go func(){
  defer close(p.done)
  defer conn.Close()
  conn.SetReadLimit(1<<20)
  for{
   var packet wsLoadPacket
   if conn.ReadJSON(&packet)!=nil{return}
   if packet.Type=="event"{tr.event(index,packet)}
   if packet.Type=="result"{select{case p.replies<-packet:default:return}}
  }
 }()
 if token!=""{
  packet,status:=p.command(ctx,"authenticate","",map[string]string{"token":token})
  if status!=200{p.close();return nil,status,fmt.Errorf("authenticate: %s",packet.Error)}
 }
 return p,101,nil
}
func(p *wsLoadPeer) close(){p.conn.Close();<-p.done}
// Caller owns exclusive command access. Reader remains active even while idle,
// so server pings and receiver events are handled independently of requests.
func(p *wsLoadPeer) command(ctx context.Context,op,sub string,payload any)(wsLoadPacket,int){
 id:=uuid.NewString()
 p.conn.SetWriteDeadline(time.Now().Add(3*time.Second))
 if p.conn.WriteJSON(map[string]any{"type":op,"request_id":id,"subscription_id":sub,"payload":payload})!=nil{return wsLoadPacket{},0}
 timer:=time.NewTimer(3*time.Second);defer timer.Stop()
 for{select{
 case <-ctx.Done():return wsLoadPacket{},0
 case <-p.done:return wsLoadPacket{},0
 case <-timer.C:return wsLoadPacket{},0
 case packet:=<-p.replies:
  if packet.RequestID!=id{continue}
  if packet.Error!=""{return packet,packet.Status}
  return packet,200
 }}
}
type wsLoadFixture struct{user,sid string;expires time.Time}
func wsLoadQueueDepth(ctx context.Context)(int64,int64,error){
 q,c:=context.WithTimeout(ctx,2*time.Second);defer c()
 p:=config.RedisClient.Pipeline();a:=p.XLen(q,services.ChatStream);b:=p.XLen(q,services.ChatDeadLetterStream)
 _,e:=p.Exec(q);return a.Val(),b.Val(),e
}
func wsLoadDrain(ctx context.Context,deadline time.Duration)(time.Duration,int64,error){
 start:=time.Now();end:=start.Add(deadline)
 for{
  n,dlq,e:=wsLoadQueueDepth(ctx);if e!=nil{return time.Since(start),dlq,e}
  if n==0{return time.Since(start),dlq,nil}
  if time.Now().After(end){return time.Since(start),dlq,errors.New("queue drain deadline")}
  select{case <-ctx.Done():return time.Since(start),dlq,ctx.Err();case <-time.After(100*time.Millisecond):}
 }
}
type wsLoadQueuePeak struct{Entries int64 `json:"entries_peak"`;DeadLetters int64 `json:"dlq_peak"`;Unavailable int `json:"unavailable_samples"`}
func wsLoadSampleQueue(ctx context.Context)func()wsLoadQueuePeak{
 stop:=make(chan struct{});out:=make(chan wsLoadQueuePeak,1)
 go func(){
  tick:=time.NewTicker(200*time.Millisecond);defer tick.Stop();p:=wsLoadQueuePeak{}
  for{
   n,d,e:=wsLoadQueueDepth(ctx);if e!=nil{p.Unavailable++}else{p.Entries=max(p.Entries,n);p.DeadLetters=max(p.DeadLetters,d)}
   select{case <-stop:out<-p;return;case <-ctx.Done():out<-p;return;case <-tick.C:}
  }
 }()
 return func()wsLoadQueuePeak{close(stop);return <-out}
}
// Verify exact persisted marker set after queue drain, including unexpected
// commits for requests whose acknowledgement was lost. No document body logged.
func wsLoadVerifyMongo(ctx context.Context,mode,prefix string,want map[string]string)error{
 field:="temp_id";kind:="text"
 if mode=="comments"{field="content";kind="livestream_comment"}
 q,c:=context.WithTimeout(ctx,15*time.Second);defer c()
 cursor,e:=config.ChatCollection.Find(q,bson.M{"message_type":kind,field:bson.M{"$regex":"^"+prefix}})
 if e!=nil{return e};defer cursor.Close(q)
 seen:=map[string]bool{}
 for cursor.Next(q){
  var doc bson.M;if e:=cursor.Decode(&doc);e!=nil{return e}
  key,ok:=doc[field].(string);if !ok{return errors.New("marker type invalid")}
  id,exists:=want[key];if !exists||seen[key]{return errors.New("unexpected or duplicate persisted marker")}
  if mode=="comments"{
   if fmt.Sprint(doc["sequence"])!=id{return errors.New("persisted comment sequence mismatch")}
  }else if doc["_id"]!=id{return errors.New("persisted chat id mismatch")}
  seen[key]=true
 }
 if e:=cursor.Err();e!=nil{return e}
 if len(seen)!=len(want){return fmt.Errorf("persisted count %d, expected %d",len(seen),len(want))}
 return nil
}
func TestWebSocketChatLoad(t *testing.T){
 if os.Getenv("TEST_WS_LOAD")!="1"{t.Fatal("use go run ./cmd/test -load-ws")}
 mode:=os.Getenv("TEST_WS_LOAD_MODE")
 switch mode{case "idle","chat","comments","queue":default:t.Fatal("invalid ws mode")}
 dsn,mongoURI,redisAddr:=os.Getenv("TEST_MYSQL_DSN"),os.Getenv("TEST_MONGO_URI"),os.Getenv("TEST_REDIS_ADDR")
 local:=func(addr string)bool{host,port,e:=net.SplitHostPort(addr);n,x:=strconv.Atoi(port);return e==nil&&x==nil&&n>0&&n<=65535&&net.ParseIP(host)!=nil&&net.ParseIP(host).IsLoopback()}
 cfg,e:=driver.ParseDSN(dsn)
 if e!=nil||cfg.Net!="tcp"||cfg.DBName!="livestream_test"||!local(cfg.Addr)||!local(redisAddr){t.Fatal("load requires disposable local SQL and Redis")}
 u,e:=url.Parse(mongoURI)
 if e!=nil||u.Scheme!="mongodb"||!local(u.Host)||u.User!=nil||u.Path!=""||u.RawQuery!=""||u.Fragment!=""{t.Fatal("load requires disposable local MongoDB")}
 t.Chdir(t.TempDir())
 for k,v:=range map[string]string{
  "APP_ENV":"test","ENABLE_TEST_STUDIO":"false","DATABASE_URL":dsn,"MONGO_URI":mongoURI,"MONGO_DATABASE":"wsload_"+strings.ReplaceAll(uuid.NewString(),"-",""),
  "REDIS_ADDR":redisAddr,"REDIS_TLS":"false","REDIS_PASSWORD":"","JWT_SECRET":"isolated-ws-load-"+uuid.NewString(),
  "LIVEKIT_URL":"","LIVEKIT_API_URL":"","LIVEKIT_API_KEY":"","LIVEKIT_API_SECRET":"","OBSERVABILITY_INTERVAL_SECONDS":"0","SESSION_ALLOWED_ORIGINS":"",
  "TRUSTED_PROXIES":"127.0.0.1","API_RATE_GLOBAL_CAPACITY":"100000","API_RATE_GLOBAL_RATE":"100000",
  "API_RATE_IP_CAPACITY":"","API_RATE_IP_RATE":"","WS_CONNECTION_IP_LIMIT":"","WS_CONNECTION_USER_LIMIT":"","WS_CONNECTION_SESSION_LIMIT":"","WS_CONNECTION_GLOBAL_LIMIT":"",
  "CHAT_QUEUE_CAPACITY":"","CHAT_QUEUE_DLQ_CAPACITY":"","CHAT_QUEUE_WORKERS":"",
 }{t.Setenv(k,v)}
 ctx,cancel:=context.WithTimeout(context.Background(),10*time.Minute);defer cancel()
 resources,e:=openStorage(ctx);if e!=nil{t.Fatal(e)}
 defer func(){if e:=resources.close();e!=nil{t.Error("storage close",e)}}()
 config.DB.Logger=logger.Default.LogMode(logger.Silent)
 old:=gin.DefaultWriter;gin.DefaultWriter=io.Discard;defer func(){gin.DefaultWriter=old}()
 count:=256;if mode=="idle"{count=1200}
 fixtures:=make([]wsLoadFixture,count)
 for i:=range fixtures{
  f:=wsLoadFixture{uuid.NewString(),uuid.NewString(),time.Now().UTC().Add(time.Hour)}
  user:=models.User{ID:f.user,Username:f.user,Email:f.user+"@example.invalid",PasswordHash:"fixture",IsVerified:true,Status:"active",Role:"user"}
  s:=models.Session{ID:f.sid,UserID:f.user,CreatedAt:time.Now(),LastSeenAt:time.Now(),ExpiresAt:f.expires}
  for _,v:=range []any{&user,&s}{if e:=config.DB.WithContext(ctx).Create(v).Error;e!=nil{t.Fatal("seed failed",e)}}
  fixtures[i]=f
 }
 liveID:=uuid.NewString()
 if mode=="comments"{
  future:=time.Now().Add(time.Hour)
  row:=models.Livestream{ID:liveID,SellerID:fixtures[0].user,Title:"Load fixture",Status:"start",StartedAt:time.Now(),SignalExpiresAt:&future,MediaCheckDueAt:&future}
  if e:=config.DB.WithContext(ctx).Create(&row).Error;e!=nil{t.Fatal(e)}
 }
 router,e:=newRouter();if e!=nil{t.Fatal(e)}
 hub:=config.Realtime;defer hub.Close()
 stop,e:=startWorkers();if e!=nil{t.Fatal(e)}
 defer func(){if stop!=nil{stop()}}()
 server:=httptest.NewServer(router);defer server.Close()
 endpoint:="ws"+strings.TrimPrefix(server.URL,"http")+"/api/ws"
 tr:=&wsLoadTracker{mode:mode,records:map[string]*wsLoadRecord{}}
 peers:=map[int]*wsLoadPeer{}
 closePeers:=func(){for _,p:=range peers{p.close()};clear(peers)}
 defer closePeers()
 report:=func(stage string,v any){t.Helper();b,e:=json.Marshal(v);if e!=nil{t.Fatal(e)};t.Logf("[load5b2] %s %s",stage,b)}
 connect:=func(i int)(*wsLoadPeer,int,error){
  f:=fixtures[i];token,_,e:=utils.GenerateAccessToken(f.user,f.sid,"user",f.user,"",f.expires);if e!=nil{return nil,0,e}
  return dialWSLoad(ctx,endpoint,i,token,tr)
 }
 pause:=func(d time.Duration){t.Helper();select{case <-ctx.Done():t.Fatal("load deadline");case <-time.After(d):}}
 waitClosed:=func(){
  t.Helper();deadline:=time.Now().Add(10*time.Second)
  for hub.ActiveConnections()!=0&&time.Now().Before(deadline){pause(50*time.Millisecond)}
  if hub.ActiveConnections()!=0{t.Fatal("active connections not released")}
  // Local removal can precede lease release; wait for the actual Redis ZSET.
  for{
   q,c:=context.WithTimeout(ctx,2*time.Second);n,e:=config.RedisClient.ZCard(q,"auth:{ws-connections}:global").Result();c()
   if e!=nil{t.Fatal("lease inspection",e)}
   if n==0{return}
   if time.Now().After(deadline){t.Fatal("distributed lease not released",n)}
   pause(50*time.Millisecond)
  }
 }
 report("configuration",map[string]any{"mode":mode,"stage_seconds":loadStageTime.Seconds(),"global_ws_message_rate":200,"global_ws_connection_limit":1000,"worker_count":8,"queue_capacity":5000,"synthetic_loopback_clients":true,"media_enabled":false,"same_process_generator":true})
 if mode=="idle"{
  last,failed:=0,0;reason:="ceiling_reached"
  for _,target:=range []int{10,50,100,250,500,750,1000,1200}{
   before:=collectTelemetry(ctx,resources,hub);var durations []time.Duration;status:=0
   for i:=len(peers);i<target;i++{
    begin:=time.Now();p,code,e:=connect(i)
    if e!=nil{status=code;break}
    peers[i]=p;durations=append(durations,time.Since(begin))
    // Sequential admission avoids turning this into an unpaced reconnect storm.
    pause(10*time.Millisecond)
   }
   pause(10*time.Second)
   active:=hub.ActiveConnections();closed:=0
   for _,p:=range peers{select{case <-p.done:closed++;default:}}
   after:=collectTelemetry(ctx,resources,hub)
   latency:=loadPercentiles(durations)
   report("idle_stage",map[string]any{"target":target,"opened":len(peers),"active":active,"client_closed":closed,"first_failure_status":status,"admission_latency":latency,"before":before,"after":after})
   if status!=0||len(peers)!=target||active!=target||closed!=0||len(after.Unavailable)>0||latency.P95>250{
    failed=target;reason="connection_or_latency_threshold";if status==429{reason="connection_policy_429"};break
   }
   last=target
  }
  closePeers();waitClosed()
  report("summary",map[string]any{"mode":mode,"last_passed_connections":last,"first_failed_connections":failed,"stop_reason":reason,"final_active":hub.ActiveConnections()})
  return
 }
 // Prepare real authenticated sockets with a unique IP per fixture. Connect
 // and subscribe slowly so setup itself does not exhaust the 200/s WS quota.
 if mode!="queue"{
  limit:=256;if mode=="comments"{limit=144}
  for i:=0;i<limit;i++{
   p,code,e:=connect(i);if e!=nil{t.Fatal("setup connect failed",i,code,e)}
   peers[i]=p
   if i>=128{
    op,payload:="chat.subscribe",map[string]string{}
    if mode=="comments"{op="comments.subscribe";payload=map[string]string{"livestream_id":liveID}}
    packet,status:=p.command(ctx,op,uuid.NewString(),payload);if status!=200{t.Fatal("setup subscribe failed",status,packet.Error)}
   }
   pause(15*time.Millisecond)
  }
 }
 _,baseDLQ,e:=wsLoadDrain(ctx,60*time.Second);if e!=nil{t.Fatal("initial queue not drained",e)}
 last,failed:=0,0;reason:="safety_ceiling_reached"
 stages:=[]int{5,10,25,50,100,150,200,250,400}
 if mode=="queue"{stages=[]int{5,10,25,50,100,200,400,800,1200,1600,2000}}
 fanout:=1;if mode=="comments"{fanout=16}else if mode=="queue"{fanout=0}
 // Per-sender mutex prevents concurrent writes to a Gorilla connection. The
 // open-loop scheduler still bounds all in-flight operations at 256.
 locks:=make([]sync.Mutex,128)
 for _,target:=range stages{
  tr.reset()
  prefix:="wsl"+strings.ReplaceAll(uuid.NewString(),"-","")+"-"
  before:=collectTelemetry(ctx,resources,hub)
  finishPools:=sampleLoadPools(resources);finishQueue:=wsLoadSampleQueue(ctx)
  stage:=runLoadStage(ctx,target,func(q context.Context,i int)(string,int){
   // The chat receiver mapping depends on i modulo 128.
   key:=prefix+strconv.Itoa(i);tr.begin(key);sender:=i%128
   if mode=="queue"{
    f,g:=fixtures[sender],fixtures[128+sender]
    value,e:=services.QueueDirectChat(q,f.user,f.user,"",g.user,"text","load fixture",key)
    if e!=nil{if errors.Is(e,services.ErrChatQueueFull)||errors.Is(e,services.ErrChatStorageUnavailable){return "queue",503};return "queue",500}
    m,ok:=value.(map[string]any);if !ok{return "queue",500};id,ok:=m["id"].(string);if !ok||id==""{return "queue",500}
    tr.accept(key,id);return "queue",200
   }
   locks[sender].Lock();defer locks[sender].Unlock()
   op,payload:="chat.send",map[string]string{"receiver_id":fixtures[128+sender].user,"message_type":"text","content":"load fixture","temp_id":key}
   if mode=="comments"{op="comments.send";payload=map[string]string{"livestream_id":liveID,"content":key}}
   packet,status:=peers[sender].command(q,op,"",payload)
   if status==200{
    var d wsLoadEvent
    if json.Unmarshal(packet.Data,&d)!=nil||len(d.ID)==0{return op,500}
    id:=strings.Trim(string(d.ID),"\"")
    tr.accept(key,id)
   }
   return op,status
  })
  peaks:=finishPools();queuePeak:=finishQueue()
  drain,dlq,drainErr:=wsLoadDrain(ctx,60*time.Second)
  // Allow events already queued for socket writers to arrive; no new traffic.
  deadline:=time.Now().Add(5*time.Second)
  for{d,_:=tr.snapshot(fanout);if d.Missing==0||time.Now().After(deadline){break};pause(25*time.Millisecond)}
  delivery,ids:=tr.snapshot(fanout)
  after:=collectTelemetry(ctx,resources,hub)
  report("stage",map[string]any{"target":target,"result":stage,"delivery":delivery,"queue_peak":queuePeak,"drain_ms":float64(drain)/float64(time.Millisecond),"dlq_before":baseDLQ,"dlq_after":dlq,"pool_peaks":peaks,"before":before,"after":after})
  if drainErr!=nil{t.Fatal("queue failed to drain",drainErr)}
  if dlq!=baseDLQ{t.Fatal("new DLQ entries",dlq-baseDLQ)}
  if delivery.Accepted!=stage.Success||delivery.Duplicate!=0||delivery.Wrong!=0||delivery.IDMismatch!=0{t.Fatal("ack or recipient integrity mismatch")}
  if e:=wsLoadVerifyMongo(ctx,mode,prefix,ids);e!=nil{t.Fatal("Mongo integrity:",e)}
  if after.HTTPAndWorkers.Dropped!=before.HTTPAndWorkers.Dropped{t.Fatal("metrics dropped")}
  why:=loadStopReason(stage)
  if why==""&&delivery.Missing>0{why="receiver_events_missing"}
  if why==""&&delivery.Latency.Count>=20&&delivery.Latency.P95>250{why="receiver_latency_threshold"}
  if why==""&&drain>5*time.Second{why="queue_drain_gt_5s"}
  if why==""&&(len(after.Unavailable)>0||queuePeak.Unavailable>0){why="telemetry_unavailable"}
  if why==""&&after.Redis!=nil&&before.Redis!=nil&&after.Redis.Timeouts>before.Redis.Timeouts{why="redis_pool_timeout"}
  if why==""&&mode!="queue"&&hub.ActiveConnections()!=len(peers){why="connection_loss"}
  if why!=""{failed=target;reason=why;break}
  last=target;pause(2*time.Second)
 }
 closePeers();waitClosed()
 report("summary",map[string]any{"mode":mode,"last_passed_target":last,"first_failed_target":failed,"stop_reason":reason,"final_active":hub.ActiveConnections(),"ceiling_reached":failed==0})
 // Deterministic backpressure: pause only this disposable application's
 // workers, lower capacity locally, enqueue 40, then resume and verify.
 if mode=="queue"{
  stop();stop=nil
  t.Setenv("CHAT_QUEUE_CAPACITY","32")
  prefix:="bp"+strings.ReplaceAll(uuid.NewString(),"-","")+"-"
  ids:=map[string]string{};rejected:=0
  for i:=0;i<40;i++{
   key:=prefix+strconv.Itoa(i);f,g:=fixtures[0],fixtures[128]
   v,e:=services.QueueDirectChat(ctx,f.user,f.user,"",g.user,"text","fixture",key)
   if errors.Is(e,services.ErrChatQueueFull){rejected++;continue}
   if e!=nil{t.Fatal("backpressure enqueue",e)}
   m,ok:=v.(map[string]any);if !ok{t.Fatal("backpressure response")};id,ok:=m["id"].(string);if !ok{t.Fatal("backpressure id")};ids[key]=id
  }
  n,d,e:=wsLoadQueueDepth(ctx);if e!=nil||n!=32||len(ids)!=32||rejected!=8||d!=baseDLQ{t.Fatal("backpressure counts",n,len(ids),rejected,d,e)}
  stop,e=startWorkers();if e!=nil{t.Fatal(e)}
  drain,dlq,e:=wsLoadDrain(ctx,60*time.Second);if e!=nil||dlq!=baseDLQ{t.Fatal("backpressure recovery",e)}
  if e:=wsLoadVerifyMongo(ctx,mode,prefix,ids);e!=nil{t.Fatal(e)}
  report("backpressure",map[string]any{"capacity":32,"accepted":len(ids),"rejected":rejected,"queue_at_capacity":n,"drain_ms":float64(drain)/float64(time.Millisecond),"persisted":len(ids),"new_dlq":dlq-baseDLQ})
 }
}
