//go:build loadhttp && loadws && stressload

package app

import (
 "context"
 "encoding/json"
 "errors"
 "fmt"
 "io"
 "net"
 "net/http"
 "net/url"
 "os"
 "os/exec"
 "path/filepath"
 "runtime"
 "runtime/debug"
 "strconv"
 "strings"
 "sync"
 "sync/atomic"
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

const stressInFlight=1024
const stressStageTime=10*time.Second
const stressGoSysLimit=uint64(1536<<20)
const stressFreeRAMLimit=uint64(2<<30)

func stressLocal(addr string)bool{
 host,port,e:=net.SplitHostPort(addr);n,x:=strconv.Atoi(port)
 return e==nil&&x==nil&&n>0&&n<=65535&&net.ParseIP(host)!=nil&&net.ParseIP(host).IsLoopback()
}
func stressValidate(dsn,mongo,redis string)error{
 c,e:=driver.ParseDSN(dsn)
 if e!=nil||c.Net!="tcp"||c.DBName!="livestream_test"||!stressLocal(c.Addr){return errors.New("stress requires local disposable MySQL")}
 u,e:=url.Parse(mongo)
 if e!=nil||u.Scheme!="mongodb"||!stressLocal(u.Host)||u.User!=nil||u.Path!=""||u.RawQuery!=""||u.Fragment!=""||!stressLocal(redis){return errors.New("stress requires local disposable Mongo/Redis")}
 return nil
}
func stressLog(t *testing.T,name string,v any){
 t.Helper();b,e:=json.Marshal(v);if e!=nil{t.Fatal(e)};t.Logf("[stress5b3] %s %s",name,b)
}
type stressBeat struct{Sys uint64 `json:"go_sys_bytes"`;Heap uint64 `json:"heap_bytes"`;Goroutines int `json:"goroutines"`;Active int `json:"active"`}
func stressRuntime(active int)stressBeat{
 var m runtime.MemStats;runtime.ReadMemStats(&m);return stressBeat{m.Sys,m.HeapAlloc,runtime.NumGoroutine(),active}
}
// The only network-facing stress routes are in a tagged Go test executable,
// bound to literal loopback and guarded by a per-run random key.
func TestStressServerProcess(t *testing.T){
 if os.Getenv("TEST_STRESS_CHILD")!="1"||os.Getenv("APP_ENV")!="test"{t.Skip("only subprocess")}
 if e:=stressValidate(os.Getenv("DATABASE_URL"),os.Getenv("MONGO_URI"),os.Getenv("REDIS_ADDR"));e!=nil{t.Fatal(e)}
 key,ready,beat,parentBeat:=os.Getenv("TEST_STRESS_KEY"),os.Getenv("TEST_STRESS_READY"),os.Getenv("TEST_STRESS_BEAT"),os.Getenv("TEST_STRESS_PARENT_BEAT")
 if key==""||ready==""||beat==""||parentBeat==""{t.Fatal("missing subprocess guard")}
 debug.SetMemoryLimit(int64(1<<30)) // soft Go GC limit, not a physical RAM guarantee
 ctx,cancel:=context.WithCancel(context.Background());defer cancel()
 // Watch the parent during initialization too. A killed test runner cannot
 // leave an orphaned stress server continuing to consume resources.
 go func(){
  tick:=time.NewTicker(time.Second);defer tick.Stop()
  for range tick.C{
   info,e:=os.Stat(parentBeat)
   if e!=nil||time.Since(info.ModTime())>30*time.Second{os.Exit(79)}
   if ctx.Err()!=nil{return}
  }
 }()
 resources,e:=openStorage(ctx);if e!=nil{t.Fatal(e)}
 defer resources.close()
 config.DB.Logger=logger.Default.LogMode(logger.Silent)
 gin.DefaultWriter=io.Discard
 router,e:=newRouter();if e!=nil{t.Fatal(e)}
 hub:=config.Realtime;defer hub.Close()
 stop,e:=startWorkers();if e!=nil{t.Fatal(e)};defer stop()
 guard:=func(c *gin.Context){if c.GetHeader("X-Stress-Key")!=key{c.AbortWithStatus(404);return};c.Next()}
 g:=router.Group("/__stress",guard)
 var httpActive atomic.Int64
 g.GET("/ping",func(c *gin.Context){c.Status(204)})
 g.GET("/quiescent",func(c *gin.Context){if httpActive.Load()==0{c.Status(204)}else{c.Status(503)}})
 g.GET("/telemetry",func(c *gin.Context){c.JSON(200,collectTelemetry(c.Request.Context(),resources,hub))})
 g.POST("/queue",func(c *gin.Context){
  var v struct{Sender string `json:"sender"`;Receiver string `json:"receiver"`;Marker string `json:"marker"`}
  if c.ShouldBindJSON(&v)!=nil{c.Status(400);return}
  m,e:=services.QueueDirectChat(c.Request.Context(),v.Sender,v.Sender,"",v.Receiver,"text","stress fixture",v.Marker)
  if e!=nil{if errors.Is(e,services.ErrChatQueueFull)||errors.Is(e,services.ErrChatStorageUnavailable){c.Status(503)}else{c.Status(500)};return}
  c.JSON(200,m)
 })
 g.POST("/hot",func(c *gin.Context){
  var v struct{User string `json:"user"`;Product string `json:"product"`}
  if c.ShouldBindJSON(&v)!=nil{c.Status(400);return}
  if _,e:=services.AdjustProductStock(v.User,v.Product,1);e!=nil{c.Status(503);return};c.Status(200)
 })
 g.POST("/slow",func(c *gin.Context){
  var v struct{User string `json:"user"`};if c.ShouldBindJSON(&v)!=nil{c.Status(400);return}
  data:=map[string]string{"content":strings.Repeat("x",16000)}
  for i:=0;i<2048;i++{if c.Request.Context().Err()!=nil{break};hub.Publish("messages:"+v.User,"stress.synthetic",data)}
  c.Status(200)
 })
 listener,e:=net.Listen("tcp","127.0.0.1:0");if e!=nil{t.Fatal(e)}
 defer listener.Close()
 writeBeat:=func(){b,_:=json.Marshal(stressRuntime(hub.ActiveConnections()));_ = os.WriteFile(beat,b,0600)}
 writeBeat()
 go func(){tick:=time.NewTicker(time.Second);defer tick.Stop();for{select{case <-ctx.Done():return;case <-tick.C:writeBeat()}}}()
 if e:=os.WriteFile(ready,[]byte(listener.Addr().String()),0600);e!=nil{t.Fatal(e)}
 handler:=http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  // Upgraded connections live for the whole socket lifetime; separately
  // await their lease release. Count HTTP business handlers, not probes.
  switch r.URL.Path{case "/api/ws","/__stress/ping","/__stress/quiescent","/__stress/telemetry":default:httpActive.Add(1);defer httpActive.Add(-1)}
  router.ServeHTTP(w,r)
 })
 server:=&http.Server{Handler:handler,ReadHeaderTimeout:5*time.Second,ReadTimeout:15*time.Second,IdleTimeout:30*time.Second,MaxHeaderBytes:32<<10}
 if e:=server.Serve(listener);e!=nil&&!errors.Is(e,http.ErrServerClosed){t.Fatal(e)}
}

type stressChild struct{cmd *exec.Cmd;done chan struct{};err error;base,beat string}
func stressStartChild(ctx context.Context,t *testing.T,dir,key,parentBeat string,overrides map[string]string)*stressChild{
 t.Helper()
 ready:=filepath.Join(dir,"ready-"+uuid.NewString());beat:=ready+".beat"
 exe,e:=os.Executable();if e!=nil{t.Fatal(e)}
 cmd:=exec.CommandContext(ctx,exe,"-test.run=^TestStressServerProcess$","-test.v","-test.timeout=0")
 cmd.Dir=dir;cmd.Stdout=os.Stdout;cmd.Stderr=os.Stderr
 cmd.Env=append(os.Environ(),"TEST_STRESS_CHILD=1","TEST_STRESS_KEY="+key,"TEST_STRESS_READY="+ready,"TEST_STRESS_BEAT="+beat,"TEST_STRESS_PARENT_BEAT="+parentBeat)
 for k,v:=range overrides{cmd.Env=append(cmd.Env,k+"="+v)}
 if e:=cmd.Start();e!=nil{t.Fatal(e)}
 p:=&stressChild{cmd:cmd,done:make(chan struct{}),beat:beat}
 go func(){p.err=cmd.Wait();close(p.done)}()
 t.Cleanup(p.kill)
 until:=time.Now().Add(90*time.Second)
 for time.Now().Before(until){
  select{case <-p.done:t.Fatal("backend exited during start",p.err);case <-ctx.Done():t.Fatal(ctx.Err());default:}
  b,e:=os.ReadFile(ready);if e==nil&&stressLocal(string(b)){p.base="http://"+string(b);return p}
  time.Sleep(100*time.Millisecond)
 }
 p.kill();t.Fatal("backend startup timeout");return nil
}
func(p *stressChild)kill(){select{case <-p.done:return;default:_=p.cmd.Process.Kill();<-p.done}}
func(p *stressChild)memory()(stressBeat,bool){
 var b stressBeat;raw,e:=os.ReadFile(p.beat);if e!=nil||json.Unmarshal(raw,&b)!=nil{return b,false}
 return b,true
}
func stressHostFree(ctx context.Context)(uint64,bool){
 if runtime.GOOS=="linux"{
  b,e:=os.ReadFile("/proc/meminfo");if e==nil{for _,line:=range strings.Split(string(b),"\n"){f:=strings.Fields(line);if len(f)>=2&&f[0]=="MemAvailable:"{n,e:=strconv.ParseUint(f[1],10,64);return n*1024,e==nil}}}
 }
 if runtime.GOOS=="windows"{
  q,c:=context.WithTimeout(ctx,4*time.Second);defer c()
  b,e:=exec.CommandContext(q,"powershell.exe","-NoProfile","-NonInteractive","-Command","(Get-CimInstance Win32_OperatingSystem).FreePhysicalMemory").Output()
  if e==nil{n,e:=strconv.ParseUint(strings.TrimSpace(string(b)),10,64);return n*1024,e==nil}
 }
 return 0,false
}
type stressWatch struct{reason atomic.Pointer[string];minFree atomic.Uint64;parentPeak atomic.Uint64;childPeak atomic.Uint64;hostSamples atomic.Int64}
func(w *stressWatch)stop(r string){w.reason.CompareAndSwap(nil,&r)}
func(w *stressWatch)why()string{if p:=w.reason.Load();p!=nil{return *p};return ""}
func stressMax(a *atomic.Uint64,v uint64){for old:=a.Load();v>old&&!a.CompareAndSwap(old,v);old=a.Load(){}}
func stressMin(a *atomic.Uint64,v uint64){for old:=a.Load();(old==0||v<old)&&!a.CompareAndSwap(old,v);old=a.Load(){}}
func stressMonitor(ctx context.Context,p *stressChild)(*stressWatch,func()){
 w:=&stressWatch{};q,c:=context.WithCancel(ctx);done:=make(chan struct{})
 go func(){
  defer close(done);tick:=time.NewTicker(time.Second);defer tick.Stop();nextHost:=time.Time{}
  for{
   select{case <-p.done:w.stop("backend_process_exited");return;default:}
   a:=stressRuntime(0);stressMax(&w.parentPeak,a.Sys)
   if a.Sys>stressGoSysLimit{w.stop("generator_go_memory_guard")}
   if b,ok:=p.memory();ok{stressMax(&w.childPeak,b.Sys);if b.Sys>stressGoSysLimit{w.stop("backend_go_memory_guard")}}
   if info,e:=os.Stat(p.beat);e==nil&&time.Since(info.ModTime())>8*time.Second{w.stop("backend_heartbeat_stalled")}
   if time.Now().After(nextHost){if n,ok:=stressHostFree(q);ok{w.hostSamples.Add(1);stressMin(&w.minFree,n);if n<stressFreeRAMLimit{w.stop("host_free_ram_guard")}};nextHost=time.Now().Add(5*time.Second)}
   if w.why()!=""{return}
   select{case <-q.Done():return;case <-tick.C:}
  }
 }()
 return w,func(){c();<-done}
}
func stressRequest(ctx context.Context,client *http.Client,base,key,path,method,token string,ip int,v any)(int,[]byte){
 var body io.Reader
 if v!=nil{b,e:=json.Marshal(v);if e!=nil{return 0,nil};body=strings.NewReader(string(b))}
 req,e:=http.NewRequestWithContext(ctx,method,base+path,body);if e!=nil{return 0,nil}
 req.Header.Set("X-Stress-Key",key)
 req.Header.Set("X-Forwarded-For",fmt.Sprintf("198.18.%d.%d",(ip/254)%254,ip%254+1))
 if token!=""{req.Header.Set("Authorization","Bearer "+token)}
 if body!=nil{req.Header.Set("Content-Type","application/json")}
 res,e:=client.Do(req);if e!=nil{return 0,nil};defer res.Body.Close()
 if res.StatusCode==200&&strings.HasPrefix(path,"/__stress/queue"){
  b,e:=io.ReadAll(io.LimitReader(res.Body,1<<20));if e!=nil{return 0,nil};return res.StatusCode,b
 }
 if res.StatusCode==200&&path=="/__stress/telemetry"{b,e:=io.ReadAll(io.LimitReader(res.Body,4<<20));if e!=nil{return 0,nil};return 200,b}
 if _,e:=io.Copy(io.Discard,res.Body);e!=nil{return 0,nil};return res.StatusCode,nil
}
func stressTelemetry(ctx context.Context,c *http.Client,p *stressChild,key string)any{
 code,b:=stressRequest(ctx,c,p.base,key,"/__stress/telemetry","GET","",0,nil)
 var m any;if code!=200||json.Unmarshal(b,&m)!=nil{return map[string]any{"unavailable":true,"status":code}}
 return m
}
type stressStage struct{
 Target int `json:"target"`;Planned int `json:"planned"`;Started int `json:"started"`;Skipped int `json:"skipped"`;Success int `json:"success"`;Failed int `json:"failed"`;RateLimited int `json:"rate_limited"`
 Offered float64 `json:"offered_seconds"`;Elapsed float64 `json:"elapsed_seconds"`;Goodput float64 `json:"goodput"`;OfferedRate float64 `json:"started_per_offered_second"`
 Status map[int]int `json:"status"`;Latency loadLatency `json:"latency"`;Operations map[string]loadLatency `json:"operations"`;Guard string `json:"guard"`
}
type stressObservation struct{op string;status int;elapsed time.Duration}
func stressRamp(ctx context.Context,target int,w *stressWatch,op func(context.Context,int)(string,int))stressStage{
 s:=stressStage{Target:target,Planned:target*int(stressStageTime/time.Second),Status:map[int]int{},Operations:map[string]loadLatency{}}
 slots:=make(chan struct{},stressInFlight);out:=make(chan stressObservation,stressInFlight)
 var wg sync.WaitGroup;var completed,success atomic.Int64
 finished:=make(chan struct{})
 go func(){
  defer close(finished);byOp:=map[string][]time.Duration{};var durations []time.Duration
  for r:=range out{
   if r.status==-1{s.Skipped++;continue} // peer busy; no command was sent
   s.Status[r.status]++;s.Started++
   if r.status>=200&&r.status<300{s.Success++}else if r.status==429{s.RateLimited++}else{s.Failed++}
   durations=append(durations,r.elapsed);byOp[r.op]=append(byOp[r.op],r.elapsed)
  }
  s.Latency=loadPercentiles(durations);for k,d:=range byOp{s.Operations[k]=loadPercentiles(d)}
 }()
 tick:=time.NewTicker(10*time.Millisecond);defer tick.Stop();start:=time.Now();next:=0;skips:=0
 var noSuccessSince time.Time
schedule:
 for next<s.Planned{
  select{case <-ctx.Done():w.stop("test_deadline");break schedule
  case <-tick.C:
   if w.why()!=""{break schedule}
   n,ok:=completed.Load(),success.Load()
   // No 250ms or 1% early stop: allow real overload. Stop issuing only
   // after sustained near-total failure, a resource guard or deadline.
   if n>=100&&ok*100<n{
    if noSuccessSince.IsZero(){noSuccessSince=time.Now()}
    if time.Since(noSuccessSince)>=3*time.Second{w.stop("near_total_failure");break schedule}
   }else{noSuccessSince=time.Time{}}
   due:=min(s.Planned,int(time.Since(start).Seconds()*float64(target)))
   burst:=max(1,target/20)
   if due-next>burst{skips+=due-next-burst;next=due-burst}
   for next<due{
    i:=next;next++
    select{case slots<-struct{}{}:
     wg.Add(1);go func(){
      defer wg.Done();defer func(){<-slots}()
      begin:=time.Now();name,code:=op(ctx,i)
      if code!=-1{completed.Add(1);if code>=200&&code<300{success.Add(1)}}
      out<-stressObservation{name,code,time.Since(begin)}
     }()
    default:skips++}
   }
  }
 }
 s.Offered=time.Since(start).Seconds();wg.Wait();close(out);<-finished
 s.Skipped+=skips;s.Elapsed=time.Since(start).Seconds();s.Guard=w.why()
 if s.Elapsed>0{s.Goodput=float64(s.Success)/s.Elapsed}
 if s.Offered>0{s.OfferedRate=float64(s.Started)/s.Offered}
 return s
}
func stressClass(s stressStage)string{
 if s.Guard!=""{return "critical"}
 if s.Started==0||s.Failed*10>=s.Started||s.RateLimited*10>=s.Started{return "overloaded"}
 if s.Goodput<float64(s.Target)*.7{return "saturated"}
 if s.Latency.P95>250||s.Latency.P99>1000||s.Failed>0||s.RateLimited>0||s.Skipped>0{return "degraded"}
 return "normal"
}
func stressBreak(s stressStage,previous float64,plateaus *int)string{
 if s.Guard!=""{return s.Guard}
 if s.Started>0&&s.Failed*10>=9*s.Started{return "hard_failure_gt_90pct"}
 if previous>0&&s.Goodput<=previous*1.10&&s.Goodput<float64(s.Target)*.7{*plateaus++}else{*plateaus=0}
 if *plateaus>=2{return "throughput_plateau_two_stages"}
 return ""
}
// Proxy faults are test-only network disconnects, not container shutdown.
// Close existing connections and reject new ones while blocked.
type stressProxy struct{listener net.Listener;target string;mu sync.Mutex;blocked bool;delay time.Duration;closed bool;pairs map[net.Conn]net.Conn}
func newStressProxy(target string)(*stressProxy,error){
 if !stressLocal(target){return nil,errors.New("nonloopback proxy target")}
 l,e:=net.Listen("tcp","127.0.0.1:0");if e!=nil{return nil,e}
 p:=&stressProxy{listener:l,target:target,pairs:map[net.Conn]net.Conn{}}
 go func(){for{c,e:=l.Accept();if e!=nil{return};go p.handle(c)}}()
 return p,nil
}
func(p *stressProxy)set(block bool,delay time.Duration){
 p.mu.Lock();defer p.mu.Unlock();p.blocked=block;p.delay=delay
 if block{for a,b:=range p.pairs{a.Close();b.Close()}}
}
func(p *stressProxy)close(){p.mu.Lock();p.closed=true;for a,b:=range p.pairs{a.Close();b.Close()};p.mu.Unlock();p.listener.Close()}
func(p *stressProxy)handle(a net.Conn){
 defer a.Close()
 p.mu.Lock();blocked:=p.blocked||p.closed;p.mu.Unlock();if blocked{return}
 b,e:=net.DialTimeout("tcp",p.target,2*time.Second);if e!=nil{return};defer b.Close()
 p.mu.Lock();if p.blocked||p.closed{p.mu.Unlock();return};p.pairs[a]=b;p.mu.Unlock()
 defer func(){p.mu.Lock();delete(p.pairs,a);p.mu.Unlock()}()
 copySide:=func(dst,src net.Conn){
  buf:=make([]byte,32768)
  for{n,e:=src.Read(buf);if n>0{
   p.mu.Lock();delay,blocked:=p.delay,p.blocked||p.closed;p.mu.Unlock();if blocked{return}
   if delay>0{time.Sleep(delay)}
   if _,we:=dst.Write(buf[:n]);we!=nil{return}
  };if e!=nil{return}}
 }
 done:=make(chan struct{});go func(){copySide(a,b);close(done);a.Close();b.Close()}()
 copySide(b,a);a.Close();b.Close();<-done
}
type stressLedger struct{mu sync.Mutex;attempt map[string]bool;accepted map[string]string}
func newStressLedger()*stressLedger{return &stressLedger{attempt:map[string]bool{},accepted:map[string]string{}}}
func(l *stressLedger)begin(k string){l.mu.Lock();l.attempt[k]=true;l.mu.Unlock()}
func(l *stressLedger)ack(k,id string){l.mu.Lock();l.accepted[k]=id;l.mu.Unlock()}
func stressVerifyMessages(ctx context.Context,mode,prefix string,l *stressLedger)(int,int,error){
 field,kind:="temp_id","text";if mode=="comments"{field,kind="content","livestream_comment"}
 q,c:=context.WithTimeout(ctx,30*time.Second);defer c()
 cur,e:=config.ChatCollection.Find(q,bson.M{"message_type":kind,field:bson.M{"$regex":"^"+prefix}});if e!=nil{return 0,0,e};defer cur.Close(q)
 seen:=map[string]bool{};ambiguous:=0
 for cur.Next(q){
  var doc bson.M;if e:=cur.Decode(&doc);e!=nil{return 0,0,e}
  k,ok:=doc[field].(string);if !ok||!l.attempt[k]||seen[k]{return 0,0,errors.New("unexpected or duplicate persisted marker")}
  seen[k]=true
  if id,ok:=l.accepted[k];ok{
   actual:=fmt.Sprint(doc["_id"]);if mode=="comments"{actual=fmt.Sprint(doc["sequence"])}
   if actual!=id{return 0,0,errors.New("acknowledged message ID mismatch")}
  }else{ambiguous++}
 }
 if e:=cur.Err();e!=nil{return 0,0,e}
 for k:=range l.accepted{if !seen[k]{return 0,0,errors.New("acknowledged message missing")}}
 return len(seen),ambiguous,nil
}
func stressQueueID(b []byte)string{var v struct{ID string `json:"id"`};if json.Unmarshal(b,&v)!=nil{return ""};return v.ID}

func TestExtremeStressRecovery(t *testing.T){
 if os.Getenv("TEST_STRESS")!="1"{t.Fatal("use go run ./cmd/test -stress")}
 mode:=os.Getenv("TEST_STRESS_MODE")
 switch mode{case "http","hot","sockets","chat","comments","queue","combined","faults","reconnect":default:t.Fatal("invalid mode")}
 maxSockets,e:=strconv.Atoi(os.Getenv("TEST_STRESS_SOCKETS"));if e!=nil||maxSockets<1000||maxSockets>20000{t.Fatal("invalid socket limit")}
 dsn,mongoURI,redisAddr:=os.Getenv("TEST_MYSQL_DSN"),os.Getenv("TEST_MONGO_URI"),os.Getenv("TEST_REDIS_ADDR")
 if e:=stressValidate(dsn,mongoURI,redisAddr);e!=nil{t.Fatal(e)}
 dir:=t.TempDir();t.Chdir(dir)
 for k,v:=range map[string]string{
  "APP_ENV":"test","ENABLE_TEST_STUDIO":"false","DATABASE_URL":dsn,"MONGO_URI":mongoURI,"MONGO_DATABASE":"stress_"+strings.ReplaceAll(uuid.NewString(),"-",""),
  "REDIS_ADDR":redisAddr,"REDIS_TLS":"false","REDIS_PASSWORD":"","JWT_SECRET":"isolated-stress-"+uuid.NewString(),
  "LIVEKIT_URL":"","LIVEKIT_API_URL":"","LIVEKIT_API_KEY":"","LIVEKIT_API_SECRET":"","OBSERVABILITY_INTERVAL_SECONDS":"0","SESSION_ALLOWED_ORIGINS":"",
  "TRUSTED_PROXIES":"127.0.0.1","API_RATE_GLOBAL_CAPACITY":"1000000","API_RATE_GLOBAL_RATE":"1000000",
  "API_RATE_IP_CAPACITY":"100000","API_RATE_IP_RATE":"100000","WS_CONNECTION_GLOBAL_LIMIT":strconv.Itoa(maxSockets),
  "WS_CONNECTION_IP_LIMIT":"","WS_CONNECTION_USER_LIMIT":"","WS_CONNECTION_SESSION_LIMIT":"",
  "CHAT_QUEUE_CAPACITY":"","CHAT_QUEUE_DLQ_CAPACITY":"","CHAT_QUEUE_WORKERS":"",
 }{t.Setenv(k,v)}
 ctx,cancel:=context.WithTimeout(context.Background(),20*time.Minute);defer cancel()
 if free,ok:=stressHostFree(ctx);ok&&free<stressFreeRAMLimit{t.Fatal("host has less than 2GiB available memory; stop before stress") }
 debug.SetMemoryLimit(int64(1<<30));resources,e:=openStorage(ctx);if e!=nil{t.Fatal(e)};defer resources.close()
 config.DB.Logger=logger.Default.LogMode(logger.Silent)
 fixtures:=make([]loadFixture,512);ids:=make([]string,0,len(fixtures))
 for i:=range fixtures{
  f:=loadFixture{user:uuid.NewString(),product:uuid.NewString(),sid:uuid.NewString(),expiry:time.Now().UTC().Add(time.Hour)}
  user:=models.User{ID:f.user,Username:f.user,Email:f.user+"@example.invalid",PasswordHash:"fixture",IsVerified:true,Status:"active",Role:"user"}
  row:=models.Product{ID:f.product,SellerID:f.user,Name:fmt.Sprintf("Stress product %04d",i),Price:100,PriceAtPurchase:100,StockQuantity:100,ImageURL:"/uploads/stress.png",Description:"Fixture",Parcel:models.ProductParcel{WeightGrams:500,LengthCM:20,WidthCM:15,HeightCM:10}}
  ses:=models.Session{ID:f.sid,UserID:f.user,CreatedAt:time.Now(),LastSeenAt:time.Now(),ExpiresAt:f.expiry}
  for _,v:=range []any{&user,&row,&ses}{if e:=config.DB.WithContext(ctx).Create(v).Error;e!=nil{t.Fatal("seed failed",e)}}
  fixtures[i]=f;ids=append(ids,f.product)
 }
 liveID:=uuid.NewString()
 if mode=="comments"||mode=="combined"{
  future:=time.Now().Add(time.Hour);row:=models.Livestream{ID:liveID,SellerID:fixtures[0].user,Title:"Stress fixture",Status:"start",StartedAt:time.Now(),SignalExpiresAt:&future,MediaCheckDueAt:&future}
  if e:=config.DB.WithContext(ctx).Create(&row).Error;e!=nil{t.Fatal(e)}
 }
 parentBeat:=filepath.Join(dir,"parent.beat");if e:=os.WriteFile(parentBeat,[]byte("alive"),0600);e!=nil{t.Fatal(e)}
 heartbeatDone:=make(chan struct{});defer close(heartbeatDone)
 go func(){tick:=time.NewTicker(time.Second);defer tick.Stop();for{select{case <-heartbeatDone:return;case <-tick.C:_=os.WriteFile(parentBeat,[]byte("alive"),0600)}}}()
 overrides:=map[string]string{}
 var sqlProxy,mongoProxy,redisProxy *stressProxy
 if mode=="faults"{
  cfg,_:=driver.ParseDSN(dsn);u,_:=url.Parse(mongoURI)
  sqlProxy,e=newStressProxy(cfg.Addr);if e!=nil{t.Fatal(e)};defer sqlProxy.close()
  mongoProxy,e=newStressProxy(u.Host);if e!=nil{t.Fatal(e)};defer mongoProxy.close()
  redisProxy,e=newStressProxy(redisAddr);if e!=nil{t.Fatal(e)};defer redisProxy.close()
  cfg.Addr=sqlProxy.listener.Addr().String()
  overrides["DATABASE_URL"]=cfg.FormatDSN();overrides["MONGO_URI"]="mongodb://"+mongoProxy.listener.Addr().String();overrides["REDIS_ADDR"]=redisProxy.listener.Addr().String()
 }
 key:=uuid.NewString();p:=stressStartChild(ctx,t,dir,key,parentBeat,overrides)
 defer func(){p.kill()}()
 trn:=&http.Transport{Proxy:nil,MaxIdleConns:stressInFlight,MaxIdleConnsPerHost:stressInFlight,MaxConnsPerHost:stressInFlight,IdleConnTimeout:15*time.Second}
 client:=&http.Client{Transport:trn,Timeout:4*time.Second,CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
 defer trn.CloseIdleConnections()
 stocks:=func()map[string]int64{
  t.Helper();var rows []struct{ID string;StockQuantity int64}
  q,c:=context.WithTimeout(ctx,10*time.Second);defer c()
  if e:=config.DB.WithContext(q).Model(&models.Product{}).Where("id IN ?",ids).Select("id, stock_quantity").Scan(&rows).Error;e!=nil{t.Fatal(e)}
  out:=map[string]int64{};for _,row:=range rows{out[row.ID]=row.StockQuantity}
  if len(out)!=len(ids){t.Fatal("fixture product set changed")};return out
 }
 stock:=func()int64{var n int64;for _,v:=range stocks(){n+=v};return n}
 waitHTTPIdle:=func()bool{
  until:=time.Now().Add(30*time.Second)
  for time.Now().Before(until){code,_:=stressRequest(ctx,client,p.base,key,"/__stress/quiescent","GET","",0,nil);if code==204{return true};if ctx.Err()!=nil{return false};time.Sleep(200*time.Millisecond)}
  return false
 }
 token:=func(i int)string{f:=fixtures[i];raw,_,e:=utils.GenerateAccessToken(f.user,f.sid,"user",f.user,"",f.expiry);if e!=nil{t.Fatal(e)};return raw}
 prefix:=func()string{return "st"+strings.ReplaceAll(uuid.NewString(),"-","")+"-"}
 read:=func(q context.Context,i int)int{path:="/api/products";if i%2==1{path="/api/livestreams"};code,_:=stressRequest(q,client,p.base,key,path,"GET","",i,nil);return code}
 queue:=func(q context.Context,i int,k string,l *stressLedger)int{
  l.begin(k);f,g:=fixtures[i%128],fixtures[128+i%128]
  code,b:=stressRequest(q,client,p.base,key,"/__stress/queue","POST","",i,map[string]string{"sender":f.user,"receiver":g.user,"marker":k})
  if code==200{if id:=stressQueueID(b);id!=""{l.ack(k,id)}else{return 0}}
  return code
 }
 _,dlqBase,e:=wsLoadDrain(ctx,60*time.Second);if e!=nil{t.Fatal("initial queue drain",e)}
 recoverHTTP:=func(label string,allowRestart bool)bool{
  t.Helper();start:=time.Now();deadline:=start.Add(30*time.Second);consecutive:=0
  for time.Now().Before(deadline){
   if read(ctx,consecutive)==200{consecutive++;if consecutive>=10{break}}else{consecutive=0}
   time.Sleep(100*time.Millisecond)
  }
  idle:=false;if consecutive>=10{idle=waitHTTPIdle()}
  restarted:=false
  if (!idle||consecutive<10)&&allowRestart{p.kill();trn.CloseIdleConnections();p=stressStartChild(ctx,t,dir,key,parentBeat,overrides);restarted=true
   for i:=0;i<10;i++{if read(ctx,i)!=200{t.Fatal("read recovery after restart failed")}};consecutive=10;idle=waitHTTPIdle()}
  stressLog(t,"recovery",map[string]any{"label":label,"elapsed_ms":time.Since(start).Milliseconds(),"consecutive_success":consecutive,"restart_required":restarted})
  if consecutive<10||!idle{t.Fatal("recovery/quiescence deadline exceeded",label)}
  return restarted
 }
 verifyQueue:=func(label,pre,kind string,l *stressLedger){
  t.Helper();d,dlq,e:=wsLoadDrain(ctx,90*time.Second)
  if e!=nil||dlq!=dlqBase{t.Fatal("queue recovery or DLQ failure",label,e,dlq-dlqBase)}
  n,a,e:=stressVerifyMessages(ctx,kind,pre,l);if e!=nil{t.Fatal("message integrity",label,e)}
  stressLog(t,"durability",map[string]any{"label":label,"acknowledged":len(l.accepted),"persisted":n,"ambiguous_commits":a,"drain_ms":d.Milliseconds(),"new_dlq":dlq-dlqBase})
 }
 waitLeases:=func(){
  t.Helper();until:=time.Now().Add(70*time.Second)
  for{q,c:=context.WithTimeout(ctx,2*time.Second);n,e:=config.RedisClient.ZCard(q,"auth:{ws-connections}:global").Result();c()
   if e==nil&&n==0{if b,ok:=p.memory();ok&&b.Active==0{return}}
   if time.Now().After(until){t.Fatal("connection lease cleanup failed",n,e)};time.Sleep(200*time.Millisecond)}
 }
 stressLog(t,"configuration",map[string]any{"mode":mode,"separate_backend_process":true,"inflight_ceiling":stressInFlight,"stage_seconds":stressStageTime.Seconds(),"socket_ceiling":maxSockets,"host_ram_guard_bytes":stressFreeRAMLimit,"go_sys_guard_bytes":stressGoSysLimit,"media":false,"ws_test_quotas_raised":true,"faults_are_tcp_proxy_disconnects":mode=="faults"})
 recoverHTTP("startup",false)

 if mode=="faults"{
  for _,f:=range []struct{name string;p *stressProxy}{{"mysql",sqlProxy},{"redis",redisProxy}}{
   before:=stock();f.p.set(true,0);start:=time.Now();statuses:=map[int]int{}
   for i:=0;i<4;i++{statuses[read(ctx,i)]++}
   v:=fixtures[0];code,_:=stressRequest(ctx,client,p.base,key,"/api/products/"+v.product+"/stock","POST",token(0),0,map[string]int{"quantity_delta":1})
   pre:=prefix();l:=newStressLedger();qc:=queue(ctx,0,pre+"0",l)
   // Let outstanding business work settle before restoring connectivity.
   if !waitHTTPIdle(){f.p.set(false,0);t.Fatal("outage handlers did not settle",f.name)}
   f.p.set(false,0)
   stressLog(t,"fault",map[string]any{"dependency":f.name,"read_status":statuses,"stock_status":code,"queue_status":qc,"outage_ms":time.Since(start).Milliseconds()})
   if statuses[200]!=0||code==200||qc==200{t.Fatal("dependency outage unexpectedly accepted operation",f.name)}
   recoverHTTP(f.name,false);verifyQueue(f.name,pre,"chat",l)
   if stock()!=before{t.Fatal("stock mutated during outage",f.name)}
  }
  // Acknowledged Redis messages must survive Mongo outage and backend kill.
  for _,restart:=range []bool{false,true}{
   pre:=prefix();l:=newStressLedger();mongoProxy.set(true,0)
   for i:=0;i<20;i++{if queue(ctx,i,pre+strconv.Itoa(i),l)!=200{mongoProxy.set(false,0);t.Fatal("Redis enqueue during Mongo outage failed")}}
   time.Sleep(2*time.Second)
   n,_,e:=wsLoadQueueDepth(ctx);if e!=nil||n==0{mongoProxy.set(false,0);t.Fatal("outage queue was not retained",n,e)}
   if restart{p.kill();trn.CloseIdleConnections()}
   mongoProxy.set(false,0);start:=time.Now()
   if restart{p=stressStartChild(ctx,t,dir,key,parentBeat,overrides)}
   recoverHTTP("mongo",false);verifyQueue("mongo",pre,"chat",l)
   stressLog(t,"fault",map[string]any{"dependency":"mongo","backend_killed":restart,"queued_during_outage":n,"acknowledged":20,"recovery_with_drain_ms":time.Since(start).Milliseconds()})
  }
  sqlProxy.set(false,100*time.Millisecond);start:=time.Now();statuses:=map[int]int{}
  for i:=0;i<5;i++{statuses[read(ctx,i)]++}
  sqlProxy.set(false,0);stressLog(t,"fault",map[string]any{"dependency":"mysql","delay_per_tcp_read_ms":100,"statuses":statuses,"elapsed_ms":time.Since(start).Milliseconds()})
  recoverHTTP("network_delay",false)
  // A receiver which does not read from the TCP socket. Synthetic fan-out
  // isolates transport backpressure from Mongo and queue throughput.
  endpoint:="ws"+strings.TrimPrefix(p.base,"http")+"/api/ws"
  raw,_,e:=websocket.DefaultDialer.Dial(endpoint,nil);if e!=nil{t.Fatal(e)}
  defer raw.Close()
  if tcp,ok:=raw.UnderlyingConn().(*net.TCPConn);ok{_ = tcp.SetReadBuffer(1024)}
  cmd:=func(op,sub string,payload any){
   t.Helper();id:=uuid.NewString();raw.SetWriteDeadline(time.Now().Add(4*time.Second));raw.SetReadDeadline(time.Now().Add(4*time.Second))
   if e:=raw.WriteJSON(map[string]any{"type":op,"request_id":id,"subscription_id":sub,"payload":payload});e!=nil{t.Fatal(e)}
   for{var packet wsLoadPacket;if e:=raw.ReadJSON(&packet);e!=nil{t.Fatal(e)};if packet.RequestID==id&&packet.Type=="result"{if packet.Error!=""{t.Fatal(packet.Error)};return}}
  }
  cmd("authenticate","",map[string]string{"token":token(0)});cmd("chat.subscribe",uuid.NewString(),map[string]string{})
  code,_:=stressRequest(ctx,client,p.base,key,"/__stress/slow","POST","",0,map[string]string{"user":fixtures[0].user})
  if code!=200{t.Fatal("slow-client synthetic publisher",code)}
  until:=time.Now().Add(15*time.Second);closed:=false
  for time.Now().Before(until){if b,ok:=p.memory();ok&&b.Active==0{closed=true;break};time.Sleep(200*time.Millisecond)}
  raw.Close();waitLeases()
  stressLog(t,"slow_client",map[string]any{"synthetic_events":2048,"closed_by_server":closed})
  if !closed{t.Fatal("slow receiver not disconnected")}
  recoverHTTP("slow_client",false)
  stressLog(t,"summary",map[string]any{"mode":mode,"recovered":true});return
 }

 endpoint:=func()string{return "ws"+strings.TrimPrefix(p.base,"http")+"/api/ws"}
 peers:=map[int]*wsLoadPeer{};tracker:=&wsLoadTracker{mode:mode,records:map[string]*wsLoadRecord{}}
 closePeers:=func(){for _,v:=range peers{v.close()};clear(peers)}
 defer closePeers()
 if mode=="sockets"||mode=="reconnect"{
  // Anonymous transport-only admission avoids conflating 5-minute access
  // token expiry with socket capacity; authenticated capacity was 5B-2.
  stages:=[]int{1000,2000,4000,8000,12000,16000,20000}
  if mode=="reconnect"{stages=[]int{100,250,500,1000,2000,4000,8000,12000,16000,20000}}
  last,failed:=0,0;reason:="socket_safety_ceiling"
  for _,target:=range stages{
   if target>maxSockets{target=maxSockets;if target<=last{break}}
   w,finish:=stressMonitor(ctx,p);start:=time.Now();var mu sync.Mutex;status:=map[int]int{};var lat []time.Duration
   first:=len(peers);if mode=="reconnect"{first=0}
   // At most 32 concurrent handshakes for idle, 256 for burst reconnect.
   width:=32;if mode=="reconnect"{width=256}
   for from:=first;from<target&&w.why()=="";from+=width{
    var wg sync.WaitGroup
    for i:=from;i<min(target,from+width);i++{wg.Add(1);go func(){
     defer wg.Done();begin:=time.Now();peer,code,e:=dialWSLoad(ctx,endpoint(),i,"",tracker)
     mu.Lock();defer mu.Unlock();status[code]++;lat=append(lat,time.Since(begin));if e==nil{peers[i]=peer}
    }()}
    wg.Wait()
    if mode=="sockets"&&len(peers)<min(target,from+width){break}
   }
   time.Sleep(5*time.Second)
   finish();b,_:=p.memory();closed:=0
   for _,v:=range peers{select{case <-v.done:closed++;default:}}
   stressLog(t,"socket_stage",map[string]any{"target":target,"connected":len(peers),"closed":closed,"status":status,"admission":loadPercentiles(lat),"elapsed_ms":time.Since(start).Milliseconds(),"backend":b,"guard":w.why(),"host_samples":w.hostSamples.Load(),"min_free_ram":w.minFree.Load()})
   if w.why()!=""||len(peers)!=target||closed!=0{
    failed=target;reason=w.why();if reason==""{reason="admission_or_transport_failure"};closePeers();break
   }
   last=target
   if mode=="reconnect"{closePeers();waitLeases();time.Sleep(2*time.Second)}
   if target==maxSockets{break}
  }
  closePeers();recoverHTTP(mode,true);waitLeases()
  stressLog(t,"summary",map[string]any{"mode":mode,"last_complete_target":last,"first_incomplete_target":failed,"stop_reason":reason,"recovered":true});return
 }

 // Actual WebSocket commands use 128 independent senders and real receivers.
 // Refresh/reconnect per stage before the 5-minute access token can expire.
 preparePeers:=func(kind string){
  t.Helper();closePeers();waitLeases()
  tracker.mode=kind
  limit:=256;if kind=="comments"{limit=144}
  for i:=0;i<limit;i++{
   v,code,e:=dialWSLoad(ctx,endpoint(),i,token(i),tracker);if e!=nil{t.Fatal("WS setup",i,code,e)};peers[i]=v
   if i>=128{op,payload:="chat.subscribe",map[string]string{};if kind=="comments"{op="comments.subscribe";payload=map[string]string{"livestream_id":liveID}};pkt,code:=v.command(ctx,op,uuid.NewString(),payload);if code!=200{t.Fatal("subscribe",code,pkt.Error)}}
  }
 }
 wsKind:="chat";if mode=="comments"{wsKind="comments"}
 usesWS:=mode=="chat"||mode=="comments"||mode=="combined"
 locks:=make([]sync.Mutex,128)
 stages:=[]int{1000,2000,4000,8000,16000,32000}
 switch mode{case "hot":stages=[]int{200,400,800,1600,3200,4000};case "queue":stages=[]int{800,1200,2000,4000,8000,16000};case "chat","comments":stages=[]int{200,400,800,1600,3200,6400,10000};case "combined":stages=[]int{1000,2000,4000,8000,16000,32000}}
 prev:=0.0;plateaus:=0;last,failed:=0,0;reason:="target_safety_ceiling"
 for _,target:=range stages{
  if usesWS{preparePeers(wsKind)}
  // Re-establish a clean baseline before each stage, but don't hide queue
  // drain latency or wait-time costs in the reported stage outcome.
  pre:=prefix();ledger:=newStressLedger();tracker.reset()
  tokens:=make([]string,len(fixtures));for i:=range tokens{tokens[i]=token(i)}
  beforeStock:=stocks()
  attempts:=make([]atomic.Int64,len(fixtures));acked:=make([]atomic.Int64,len(fixtures));uncertain:=make([]atomic.Int64,len(fixtures))
  before:=stressTelemetry(ctx,client,p,key);w,finish:=stressMonitor(ctx,p);finishQueue:=wsLoadSampleQueue(ctx)
  stage:=stressRamp(ctx,target,w,func(q context.Context,i int)(string,int){
   k:=pre+strconv.Itoa(i)
   op:=mode
   if mode=="combined"{switch i%10{case 0,1:op="queue";case 2,3:op="chat";default:op="http"}}
   switch op{
   case "http":
    if i%5==0{j:=(i/5)%len(fixtures);f:=fixtures[j];attempts[j].Add(1);code,_:=stressRequest(q,client,p.base,key,"/api/products/"+f.product+"/stock","POST",tokens[j],i%60000,map[string]int{"quantity_delta":1});if code==200{acked[j].Add(1)}else if code==0||code>=500{uncertain[j].Add(1)};return "stock",code}
    return "read",read(q,i%60000)
   case "hot":
    attempts[0].Add(1);f:=fixtures[0];code,_:=stressRequest(q,client,p.base,key,"/__stress/hot","POST","",i,map[string]string{"user":f.user,"product":f.product});if code==200{acked[0].Add(1)}else if code==0||code>=500{uncertain[0].Add(1)};return "stock",code
   case "queue":return "queue",queue(q,i,k,ledger)
   case "chat","comments":
    sender:=i%128;if !locks[sender].TryLock(){return op,-1};defer locks[sender].Unlock()
    ledger.begin(k);tracker.begin(k)
    cmd,payload:="chat.send",map[string]string{"receiver_id":fixtures[128+sender].user,"message_type":"text","content":"stress fixture","temp_id":k}
    if op=="comments"{cmd="comments.send";payload=map[string]string{"livestream_id":liveID,"content":k}}
    packet,code:=peers[sender].command(q,cmd,"",payload)
    if code==200{var v wsLoadEvent;if json.Unmarshal(packet.Data,&v)!=nil||len(v.ID)==0{return op,0};id:=strings.Trim(string(v.ID),"\"");ledger.ack(k,id);tracker.accept(k,id)}
    return op,code
   }
   return "unknown",500
  })
  finish();stage.Guard=w.why();queuePeak:=finishQueue()
  after:=stressTelemetry(ctx,client,p,key)
  stressLog(t,"stage",map[string]any{"mode":mode,"result":stage,"state":stressClass(stage),"before":before,"after":after,"queue_peak":queuePeak,"parent_peak_go_sys":w.parentPeak.Load(),"backend_peak_go_sys":w.childPeak.Load(),"min_free_ram":w.minFree.Load(),"host_samples":w.hostSamples.Load()})
  // Recover the child if it died or no longer answers before integrity checks.
  // A restart is a measured result, not silently treated as automatic recovery.
  if recoverHTTP("after_stage_"+strconv.Itoa(target),true)&&stage.Guard==""{stage.Guard="backend_restart_required"}
  // Stop socket command workers before reconciling persisted records.
  // Give already emitted events a short observation window first.
  if usesWS{time.Sleep(500*time.Millisecond);closePeers();waitLeases()}
  current:=stocks();var totalDelta,totalAck,totalAttempt,totalUncertain int64
  for i,f:=range fixtures{
   delta:=current[f.product]-beforeStock[f.product];a,u,n:=acked[i].Load(),uncertain[i].Load(),attempts[i].Load()
   if delta<a||delta>a+u{t.Fatal("per-product stock integrity violation",i,delta,a,u)}
   totalDelta+=delta;totalAck+=a;totalAttempt+=n;totalUncertain+=u
  }
  stressLog(t,"stock_integrity",map[string]any{"products_checked":len(fixtures),"attempts":totalAttempt,"acknowledged":totalAck,"uncertain_outcomes":totalUncertain,"actual_delta":totalDelta,"ambiguous_commits":totalDelta-totalAck})
  if mode=="queue"||usesWS{kind:="chat";if mode=="comments"{kind="comments"};verifyQueue(mode,pre,kind,ledger)}
  if usesWS{
   fan:=1;if wsKind=="comments"{fan=16}
   d,_:=tracker.snapshot(fan);stressLog(t,"delivery",d)
   if d.Duplicate!=0||d.Wrong!=0||d.IDMismatch!=0{t.Fatal("WebSocket event integrity")}
   // Missing volatile events under overload are recorded, not confused with
   // lost acknowledged durable messages. Reconnect/history remains separate.
  }
  last=target
  why:=stressBreak(stage,prev,&plateaus)
  if why!=""{failed=target;reason=why;break}
  prev=stage.Goodput
  closePeers();waitLeases();time.Sleep(2*time.Second)
 }
 closePeers();recoverHTTP("final",true);waitLeases()
 stressLog(t,"summary",map[string]any{"mode":mode,"last_attempted_target":last,"stop_target":failed,"stop_reason":reason,"recovered":true,"ceiling_reached":failed==0})
}

func TestStressStopPolicy(t *testing.T){
 s:=stressStage{Target:1000,Started:10000,Success:9990,Failed:10,Goodput:999,Latency:loadLatency{P95:500,P99:1500}}
 p:=0
 if why:=stressBreak(s,0,&p);why!=""{t.Fatal("latency alone must not stop stress",why)}
 s.Target=4000;s.Goodput=1000
 if why:=stressBreak(s,999,&p);why!=""{t.Fatal("single plateau stopped",why)}
 s.Target=8000
 if why:=stressBreak(s,1000,&p);why!="throughput_plateau_two_stages"{t.Fatal(why)}
 s.Guard="host_free_ram_guard"
 if why:=stressBreak(s,1000,&p);why!=s.Guard{t.Fatal(why)}
 s.Guard="";s.Failed=9500
 if why:=stressBreak(s,0,&p);why!="hard_failure_gt_90pct"{t.Fatal(why)}
}
