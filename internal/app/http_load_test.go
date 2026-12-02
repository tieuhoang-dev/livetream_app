//go:build loadhttp

package app

import (
 "context"
 "encoding/json"
 "fmt"
 "io"
 "math"
 "net"
 "net/http"
 "net/http/httptest"
 "net/url"
 "os"
 "sort"
 "strconv"
 "strings"
 "sync"
 "sync/atomic"
 "testing"
 "time"

 "github.com/gin-gonic/gin"
 driver "github.com/go-sql-driver/mysql"
 "github.com/google/uuid"
 "gorm.io/gorm/logger"
 "livesteam_app/config"
 "livesteam_app/controller/services"
 "livesteam_app/models"
 "livesteam_app/utils"
)

const loadStageTime=10*time.Second
const loadConcurrency=256
const loadIdentities=512

type loadObservation struct { op string; status int; elapsed time.Duration }
type loadLatency struct {
 Count int `json:"count"`
 P50 float64 `json:"p50_ms"`
 P95 float64 `json:"p95_ms"`
 P99 float64 `json:"p99_ms"`
 Max float64 `json:"max_ms"`
}
type loadStage struct {
 Target int `json:"target_rps"`
 Planned int `json:"planned"`
 Started int `json:"started"`
 Skipped int `json:"generator_skipped"`
 Success int `json:"success"`
 RateLimited int `json:"rate_limited"`
 Failed int `json:"other_failed"`
 Writes int `json:"successful_writes"`
 Elapsed float64 `json:"elapsed_seconds"`
 OfferedSeconds float64 `json:"offered_seconds"`
 CompletedRPS float64 `json:"completed_rps"`
 Goodput float64 `json:"goodput_rps"`
 EarlyStop bool `json:"early_stop"`
 Status map[int]int `json:"status_counts"`
 Latency loadLatency `json:"latency"`
 Operations map[string]loadLatency `json:"operations"`
}
func loadPercentiles(d []time.Duration)loadLatency{
 if len(d)==0{return loadLatency{}}
 sort.Slice(d,func(i,j int)bool{return d[i]<d[j]})
 ms:=func(v time.Duration)float64{return float64(v)/float64(time.Millisecond)}
 q:=func(p float64)float64{return ms(d[int(math.Ceil(p*float64(len(d))))-1])}
 return loadLatency{len(d),q(.5),q(.95),q(.99),ms(d[len(d)-1])}
}
func loadStopReason(s loadStage)string{
 if s.EarlyStop{return "emergency_error_threshold"}
 if s.Started==0{return "no_requests_started"}
 if float64(s.Failed)/float64(s.Started)>.01{return "unexpected_error_rate_gt_1pct"}
 if float64(s.RateLimited)/float64(s.Started)>.01{return "rate_limited_gt_1pct"}
 if s.Latency.P95>250||s.Latency.P99>1000{return "latency_threshold"}
 for _,l:=range s.Operations{if l.Count>=20&&(l.P95>250||l.P99>1000){return "operation_latency_threshold"}}
 if s.Skipped>0&&float64(s.Skipped)/float64(s.Planned)>.05{return "generator_or_inflight_saturation"}
 if s.Goodput<float64(s.Target)*.95{return "goodput_below_95pct_target"}
 return ""
}
func TestLoadStopPolicy(t *testing.T){
 s:=loadStage{Target:100,Planned:1000,Started:1000,Success:1000,Goodput:100,Latency:loadLatency{P95:100,P99:200}}
 if r:=loadStopReason(s);r!=""{t.Fatal(r)}
 cases:=[]struct{ change func(*loadStage); want string }{
  {func(v *loadStage){v.Failed=11},"unexpected_error_rate_gt_1pct"},
  {func(v *loadStage){v.RateLimited=11},"rate_limited_gt_1pct"},
  {func(v *loadStage){v.Latency.P95=251},"latency_threshold"},
  {func(v *loadStage){v.EarlyStop=true},"emergency_error_threshold"},
  {func(v *loadStage){v.Skipped=51},"generator_or_inflight_saturation"},
  {func(v *loadStage){v.Goodput=94},"goodput_below_95pct_target"},
 }
 for _,c:=range cases{v:=s;c.change(&v);if r:=loadStopReason(v);r!=c.want{t.Fatalf("got %s want %s",r,c.want)}}
}
// Open-loop paced arrivals, bounded in-flight, no unbounded backlog. Skips are
// recorded instead of silently reducing the offered load. All admitted jobs drain.
func runLoadStage(ctx context.Context,target int,op func(context.Context,int)(string,int))loadStage{
 planned:=target*int(loadStageTime/time.Second)
 s:=loadStage{Target:target,Planned:planned,Status:map[int]int{},Operations:map[string]loadLatency{}}
 slots:=make(chan struct{},loadConcurrency)
 results:=make(chan loadObservation,planned)
 var wg sync.WaitGroup
 var hardErrors atomic.Int64
 var completed atomic.Int64
 tick:=time.NewTicker(10*time.Millisecond);defer tick.Stop()
 started:=time.Now()
 next:=0
schedule:
 for next<planned{
  select{
  case <-ctx.Done():s.EarlyStop=true;break schedule
  case <-tick.C:
   n:=completed.Load();bad:=hardErrors.Load()
   if bad>=10&&bad*20>=n{s.EarlyStop=true;break schedule}
   due:=min(planned,int(time.Since(started).Seconds()*float64(target)))
   // Do not replay a large delayed burst if the generator itself stalls.
   burst:=max(1,target/10)
   if due-next>burst{s.Skipped+=due-next-burst;next=due-burst}
   for next<due{
    i:=next;next++
    select{
    case slots<-struct{}{}:
     s.Started++;wg.Add(1)
     go func(){
      defer wg.Done();defer func(){<-slots}()
      begin:=time.Now()
      name,status:=op(ctx,i)
      if status==0||status>=500{hardErrors.Add(1)}
      completed.Add(1)
      results<-loadObservation{name,status,time.Since(begin)}
     }()
    default:s.Skipped++
    }
   }
  }
 }
 s.OfferedSeconds=time.Since(started).Seconds()
 wg.Wait();close(results)
 s.Elapsed=time.Since(started).Seconds()
 durations:=make([]time.Duration,0,s.Started)
 byOp:=map[string][]time.Duration{}
 for r:=range results{
  s.Status[r.status]++
  switch{case r.status>=200&&r.status<300:s.Success++;if r.op=="stock"{s.Writes++}
  case r.status==429:s.RateLimited++
  default:s.Failed++}
  durations=append(durations,r.elapsed);byOp[r.op]=append(byOp[r.op],r.elapsed)
 }
 s.Latency=loadPercentiles(durations)
 for name,d:=range byOp{s.Operations[name]=loadPercentiles(d)}
 s.CompletedRPS=float64(s.Started)/s.Elapsed
 s.Goodput=float64(s.Success)/s.Elapsed
 return s
}
type loadFixture struct{user,product,sid,token string; expiry time.Time}
type loadPoolPeaks struct{SQLInUse int `json:"mysql_in_use_peak"`; SQLOpen int `json:"mysql_open_peak"`; RedisInUse uint32 `json:"redis_in_use_peak"`}
func sampleLoadPools(s *storage)(func()loadPoolPeaks){
 done:=make(chan struct{});out:=make(chan loadPoolPeaks,1)
 go func(){
  p:=loadPoolPeaks{}
  tick:=time.NewTicker(50*time.Millisecond);defer tick.Stop()
  for{
   a,b:=s.sql.Stats(),s.redis.PoolStats()
   p.SQLInUse=max(p.SQLInUse,a.InUse);p.SQLOpen=max(p.SQLOpen,a.OpenConnections)
   if b.TotalConns>=b.IdleConns{p.RedisInUse=max(p.RedisInUse,b.TotalConns-b.IdleConns)}
   select{case <-done:out<-p;return;case <-tick.C:}
  }
 }()
 return func()loadPoolPeaks{close(done);return <-out}
}
// Global counters belong to the disposable MySQL instance; absence is explicit.
func loadMySQLStatus(ctx context.Context,s *storage)map[string]uint64{
 q,cancel:=context.WithTimeout(ctx,2*time.Second);defer cancel()
 rows,e:=s.sql.QueryContext(q,"SHOW GLOBAL STATUS WHERE Variable_name IN ('Innodb_row_lock_waits','Innodb_row_lock_time','Innodb_deadlocks','Threads_running','Aborted_clients')")
 if e!=nil{return nil};defer rows.Close()
 out:=map[string]uint64{}
 for rows.Next(){var k,v string;if rows.Scan(&k,&v)!=nil{return nil};if n,e:=strconv.ParseUint(v,10,64);e==nil{out[k]=n}}
 if rows.Err()!=nil{return nil};return out
}
func TestHTTPDatabaseLoad(t *testing.T){
 if os.Getenv("TEST_HTTP_LOAD")!="1"{t.Fatal("use go run ./cmd/test -load-http")}
 mode:=os.Getenv("TEST_HTTP_LOAD_MODE")
 switch mode{case "mixed","read","write","protected","hot":default:t.Fatal("invalid load mode")}
 dsn,mongoURI,redisAddr:=os.Getenv("TEST_MYSQL_DSN"),os.Getenv("TEST_MONGO_URI"),os.Getenv("TEST_REDIS_ADDR")
 local:=func(addr string)bool{host,port,e:=net.SplitHostPort(addr);n,x:=strconv.Atoi(port);return e==nil&&x==nil&&n>0&&n<=65535&&net.ParseIP(host)!=nil&&net.ParseIP(host).IsLoopback()}
 cfg,e:=driver.ParseDSN(dsn)
 if e!=nil||cfg.Net!="tcp"||cfg.DBName!="livestream_test"||!local(cfg.Addr)||!local(redisAddr){t.Fatal("load requires disposable local SQL and Redis")}
 u,e:=url.Parse(mongoURI)
 if e!=nil||u.Scheme!="mongodb"||!local(u.Host)||u.User!=nil||u.Path!=""||u.RawQuery!=""||u.Fragment!=""{t.Fatal("load requires disposable local MongoDB")}
 t.Chdir(t.TempDir())
 for k,v:=range map[string]string{
  "APP_ENV":"test","ENABLE_TEST_STUDIO":"false","DATABASE_URL":dsn,"MONGO_URI":mongoURI,"MONGO_DATABASE":"load_"+strings.ReplaceAll(uuid.NewString(),"-",""),
  "REDIS_ADDR":redisAddr,"REDIS_TLS":"false","REDIS_PASSWORD":"","JWT_SECRET":"isolated-load-only-"+uuid.NewString(),
  "LIVEKIT_URL":"","LIVEKIT_API_URL":"","LIVEKIT_API_KEY":"","LIVEKIT_API_SECRET":"","OBSERVABILITY_INTERVAL_SECONDS":"0","SESSION_ALLOWED_ORIGINS":"",
  "TRUSTED_PROXIES":"","API_RATE_IP_CAPACITY":"","API_RATE_IP_RATE":"","API_RATE_GLOBAL_CAPACITY":"","API_RATE_GLOBAL_RATE":"",
 }{t.Setenv(k,v)}
 if mode!="protected"{
  // Only the private loopback test server trusts the synthetic client IPs.
  // Keep real per-client and per-user Redis buckets; raise only global test quota.
  t.Setenv("TRUSTED_PROXIES","127.0.0.1")
  t.Setenv("API_RATE_GLOBAL_CAPACITY","100000")
  t.Setenv("API_RATE_GLOBAL_RATE","100000")
 }
 ctx,cancel:=context.WithTimeout(context.Background(),10*time.Minute);defer cancel()
 resources,e:=openStorage(ctx);if e!=nil{t.Fatal(e)}
 defer func(){if e:=resources.close();e!=nil{t.Error("storage close failed",e)}}()
 // Suppress per-request and per-SQL statement logging in the benchmark process
 // only; retain security audit and structured telemetry. No production changes.
 config.DB.Logger=logger.Default.LogMode(logger.Silent)
 oldWriter:=gin.DefaultWriter;gin.DefaultWriter=io.Discard;defer func(){gin.DefaultWriter=oldWriter}()
 fixtures:=make([]loadFixture,loadIdentities);ids:=make([]string,0,len(fixtures))
 for i:=range fixtures{
  f:=loadFixture{user:uuid.NewString(),product:uuid.NewString(),sid:uuid.NewString(),expiry:time.Now().UTC().Add(time.Hour)}
  user:=models.User{ID:f.user,Username:f.user,Email:f.user+"@example.invalid",PasswordHash:"fixture",IsVerified:true,Status:"active",Role:"user"}
  row:=models.Product{ID:f.product,SellerID:f.user,Name:fmt.Sprintf("Load product %04d",i),Price:100,PriceAtPurchase:100,StockQuantity:100,ImageURL:"/uploads/load.png",Description:"Fixture",Parcel:models.ProductParcel{WeightGrams:500,LengthCM:20,WidthCM:15,HeightCM:10}}
  ses:=models.Session{ID:f.sid,UserID:f.user,CreatedAt:time.Now(),LastSeenAt:time.Now(),ExpiresAt:f.expiry}
  for _,v:=range []any{&user,&row,&ses}{if e:=config.DB.WithContext(ctx).Create(v).Error;e!=nil{t.Fatal("seed failed",e)}}
  fixtures[i]=f;ids=append(ids,f.product)
 }
 router,e:=newRouter();if e!=nil{t.Fatal(e)}
 hub:=config.Realtime;defer hub.Close()
 stop,e:=startWorkers();if e!=nil{t.Fatal(e)};defer stop()
 server:=httptest.NewServer(router);defer server.Close()
 transport:=&http.Transport{Proxy:nil,MaxIdleConns:loadConcurrency,MaxIdleConnsPerHost:loadConcurrency,MaxConnsPerHost:loadConcurrency,IdleConnTimeout:30*time.Second}
 client:=&http.Client{Transport:transport,Timeout:3*time.Second,CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
 defer client.CloseIdleConnections()
 report:=func(stage string,v any){t.Helper();b,e:=json.Marshal(v);if e!=nil{t.Fatal(e)};t.Logf("[load5b1] %s %s",stage,b)}
 stock:=func()int64{
  t.Helper();var sum int64
  q,c:=context.WithTimeout(ctx,5*time.Second);defer c()
  if e:=config.DB.WithContext(q).Model(&models.Product{}).Where("id IN ?",ids).Select("COALESCE(SUM(stock_quantity),0)").Scan(&sum).Error;e!=nil{t.Fatal("stock integrity unavailable",e)}
  return sum
 }
 writeSeq:=0
 // Token renewal before each stage is excluded from measurement; no login load.
 refresh:=func(){for i:=range fixtures{f:=&fixtures[i];raw,_,e:=utils.GenerateAccessToken(f.user,f.sid,"user",f.user,"",f.expiry);if e!=nil{t.Fatal(e)};f.token=raw}}
 refresh()
 operation:=func(stageOffset int)func(context.Context,int)(string,int){
  return func(q context.Context,i int)(string,int){
   if mode=="hot"{_,e:=services.AdjustProductStock(fixtures[0].user,fixtures[0].product,1);if e!=nil{return "stock",500};return "stock",200}
   write:=mode=="write"||(mode=="mixed"&&i%5==0)
   name,path,method:="products","/api/products","GET"
   var body io.Reader
   var token string
   if write{
    j:=i;if mode=="mixed"{j=i/5}
    f:=fixtures[(stageOffset+j)%len(fixtures)]
    name,path,method="stock","/api/products/"+f.product+"/stock","POST"
    body=strings.NewReader("{\"quantity_delta\":1}");token=f.token
   }else if i%2==1{name,path="livestreams","/api/livestreams"}
   req,e:=http.NewRequestWithContext(q,method,server.URL+path,body);if e!=nil{return name,0}
   if token!=""{req.Header.Set("Authorization","Bearer "+token);req.Header.Set("Content-Type","application/json")}
   if mode!="protected"{n:=(stageOffset+i)%loadIdentities;req.Header.Set("X-Forwarded-For",fmt.Sprintf("198.18.%d.%d",n/254,n%254+1))}
   res,e:=client.Do(req);if e!=nil{return name,0}
   _,e=io.Copy(io.Discard,res.Body);res.Body.Close();if e!=nil{return name,0}
   return name,res.StatusCode
  }
 }
 // A real HTTP smoke probe catches configuration/route failures before ramping.
 probe:=operation(0)
 if mode=="hot"||mode=="write"||mode=="mixed"{
  before:=stock();_,code:=probe(ctx,0);if code!=200||stock()!=before+1{t.Fatal("write smoke failed",code)}
 }
 if mode!="hot"&&mode!="write"{_,code:=probe(ctx,1);if code!=200{t.Fatal("read smoke failed",code)}}
 report("configuration",map[string]any{"mode":mode,"stage_seconds":loadStageTime.Seconds(),"max_in_flight":loadConcurrency,"identities":loadIdentities,"max_target_rps":2000,"p95_limit_ms":250,"p99_limit_ms":1000,"max_error_rate":.01,"minimum_goodput_ratio":.95,"media_enabled":false,"same_process_generator":true})
 lastPassed:=0
 firstFailed:=0
 reason:="safety_ceiling_reached"
 for _,target:=range []int{5,10,25,50,100,200,400,800,1200,1600,2000}{
  refresh()
  beforeStock:=stock()
  before:=collectTelemetry(ctx,resources,hub);dbBefore:=loadMySQLStatus(ctx,resources)
  if before.SQL==nil||before.Redis==nil||len(before.Unavailable)>0{t.Fatal("pre-stage telemetry unavailable",before.Unavailable)}
  report("stage_start",map[string]any{"target_rps":target,"telemetry":before,"mysql_status":dbBefore})
  finish:=sampleLoadPools(resources)
  stage:=runLoadStage(ctx,target,operation(writeSeq))
  peaks:=finish()
  writeSeq+=stage.Planned
  after:=collectTelemetry(ctx,resources,hub);dbAfter:=loadMySQLStatus(ctx,resources)
  afterStock:=stock()
  report("stage",map[string]any{"result":stage,"pool_peaks":peaks,"telemetry":after,"mysql_status":dbAfter,"stock_delta":afterStock-beforeStock})
  if afterStock-beforeStock!=int64(stage.Writes){t.Fatal("stock integrity mismatch; possible ambiguous committed write or lost update")}
  if after.HTTPAndWorkers.Dropped!=before.HTTPAndWorkers.Dropped{t.Fatal("metrics dropped")}
  if after.SQL==nil||after.Redis==nil||len(after.Unavailable)>0{firstFailed=target;reason="telemetry_dependency_unavailable";break}
  if after.Redis.Timeouts>before.Redis.Timeouts{firstFailed=target;reason="redis_pool_timeout";break}
  if r:=loadStopReason(stage);r!=""{firstFailed=target;reason=r;break}
  lastPassed=target
  // No increase after failure; short rest is outside stage throughput.
  select{case <-ctx.Done():t.Fatal("load deadline");case <-time.After(2*time.Second):}
 }
 report("summary",map[string]any{"mode":mode,"last_passed_target_rps":lastPassed,"first_failed_target_rps":firstFailed,"stop_reason":reason,"ceiling_reached":firstFailed==0,"note":"threshold stop is a measurement result, not a failed harness; no higher stage attempted"})
}
