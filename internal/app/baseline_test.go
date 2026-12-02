//go:build baseline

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
 "strings"
 "testing"
 "time"

 driver "github.com/go-sql-driver/mysql"
 "github.com/google/uuid"
 "github.com/gorilla/websocket"
 "livesteam_app/config"
 "livesteam_app/models"
)

type clientBaseline struct{
 Operation string `json:"operation"`
 Count int `json:"count"`
 P50MS float64 `json:"p50_ms"`
 P95MS float64 `json:"p95_ms"`
 P99MS float64 `json:"p99_ms"`
 MaxMS float64 `json:"max_ms"`
}
func describeBaseline(op string,d []time.Duration)clientBaseline{
 sort.Slice(d,func(i,j int)bool{return d[i]<d[j]})
 ms:=func(v time.Duration)float64{return float64(v)/float64(time.Millisecond)}
 pct:=func(p float64)float64{return ms(d[int(math.Ceil(p*float64(len(d))))-1])}
 return clientBaseline{op,len(d),pct(.5),pct(.95),pct(.99),ms(d[len(d)-1])}
}
func TestSystemBaseline(t *testing.T){
 if os.Getenv("TEST_BASELINE")!="1"{t.Fatal("use go run ./cmd/test -baseline")}
 dsn,mongoURI,redisAddr:=os.Getenv("TEST_MYSQL_DSN"),os.Getenv("TEST_MONGO_URI"),os.Getenv("TEST_REDIS_ADDR")
 local:=func(addr string)bool{host,port,e:=net.SplitHostPort(addr);return e==nil&&port!=""&&net.ParseIP(host)!=nil&&net.ParseIP(host).IsLoopback()}
 cfg,e:=driver.ParseDSN(dsn)
 if e!=nil||cfg.Net!="tcp"||cfg.DBName!="livestream_test"||!local(cfg.Addr)||!local(redisAddr){t.Fatal("baseline requires disposable local SQL and Redis")}
 u,e:=url.Parse(mongoURI)
 if e!=nil||u.Scheme!="mongodb"||!local(u.Host)||u.User!=nil||u.Path!=""||u.RawQuery!=""{t.Fatal("baseline requires disposable local MongoDB")}
 t.Chdir(t.TempDir())
 for k,v:=range map[string]string{"APP_ENV":"test","ENABLE_TEST_STUDIO":"false","DATABASE_URL":dsn,"MONGO_URI":mongoURI,"MONGO_DATABASE":"baseline_"+strings.ReplaceAll(uuid.NewString(),"-",""),"REDIS_ADDR":redisAddr,"REDIS_TLS":"false","REDIS_PASSWORD":"","JWT_SECRET":"isolated-baseline-only","LIVEKIT_URL":"","LIVEKIT_API_URL":"","LIVEKIT_API_KEY":"","LIVEKIT_API_SECRET":"","OBSERVABILITY_INTERVAL_SECONDS":"0","SESSION_ALLOWED_ORIGINS":""}{t.Setenv(k,v)}
 ctx,cancel:=context.WithTimeout(context.Background(),90*time.Second);defer cancel()
 resources,e:=openStorage(ctx);if e!=nil{t.Fatal(e)}
 defer func(){if e:=resources.close();e!=nil{t.Error("storage close failed",e)}}()
 seller:=uuid.NewString()
 if e:=config.DB.WithContext(ctx).Create(&models.User{ID:seller,Username:seller,Email:seller+"@example.invalid",PasswordHash:"fixture",IsVerified:true,Status:"active",Role:"user"}).Error;e!=nil{t.Fatal(e)}
 for i:=0;i<20;i++{
  if e:=config.DB.WithContext(ctx).Create(&models.Product{ID:uuid.NewString(),SellerID:seller,Name:fmt.Sprintf("Baseline product %02d",i),Price:100,PriceAtPurchase:100,StockQuantity:100,ImageURL:"/uploads/baseline.png",Description:"Fixture",Parcel:models.ProductParcel{WeightGrams:500,LengthCM:20,WidthCM:15,HeightCM:10}}).Error;e!=nil{t.Fatal(e)}
 }
 router,e:=newRouter();if e!=nil{t.Fatal(e)}
 hub:=config.Realtime;defer hub.Close()
 stop,e:=startWorkers();if e!=nil{t.Fatal(e)};defer stop()
 server:=httptest.NewServer(router);defer server.Close()
 client:=&http.Client{Timeout:3*time.Second}
 defer client.CloseIdleConnections()
 get:=func(path string)time.Duration{
  t.Helper()
  req,e:=http.NewRequestWithContext(ctx,http.MethodGet,server.URL+path,nil);if e!=nil{t.Fatal(e)}
  start:=time.Now();res,e:=client.Do(req);if e!=nil{t.Fatal(e)}
  _,e=io.Copy(io.Discard,res.Body);res.Body.Close()
  if e!=nil||res.StatusCode!=200{t.Fatal("baseline HTTP unexpected response",path,res.StatusCode,e)}
  return time.Since(start)
 }
 for i:=0;i<4;i++{get("/api/products");time.Sleep(200*time.Millisecond)}
 before:=collectTelemetry(ctx,resources,hub)
 if before.Queue==nil||before.Lives==nil||before.SQL==nil||before.Redis==nil{t.Fatal("baseline telemetry unavailable",before.Unavailable)}
 times:=map[string][]time.Duration{}
 started:=time.Now()
 for i:=0;i<40;i++{
  path:="/api/products";if i%2==1{path="/api/livestreams"}
  times[path]=append(times[path],get(path))
  time.Sleep(200*time.Millisecond)
 }
 elapsed:=time.Since(started).Seconds()
 conn,_,e:=websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL,"http")+"/api/ws",nil);if e!=nil{t.Fatal(e)}
 defer conn.Close()
 for i:=0;i<5;i++{
  start:=time.Now();id:=fmt.Sprint(i)
  conn.SetWriteDeadline(time.Now().Add(3*time.Second));conn.SetReadDeadline(time.Now().Add(3*time.Second))
  if e:=conn.WriteJSON(map[string]any{"type":"lives.list","request_id":id,"payload":map[string]any{}});e!=nil{t.Fatal(e)}
  var out struct{RequestID string `json:"request_id"`;Error string `json:"error"`}
  if e:=conn.ReadJSON(&out);e!=nil||out.Error!=""||out.RequestID!=id{t.Fatal("baseline WS command failed",e)}
  times["ws:lives.list"]=append(times["ws:lives.list"],time.Since(start))
  time.Sleep(500*time.Millisecond)
 }
 during:=collectTelemetry(ctx,resources,hub)
 if during.WSActive!=1{t.Fatal("WS active gauge incorrect",during.WSActive)}
 conn.Close()
 deadline:=time.Now().Add(3*time.Second)
 for hub.ActiveConnections()!=0&&time.Now().Before(deadline){time.Sleep(20*time.Millisecond)}
 after:=collectTelemetry(ctx,resources,hub)
 if after.WSActive!=0||after.Queue==nil||after.Lives==nil||after.HTTPAndWorkers.Dropped!=0{t.Fatal("baseline final telemetry incorrect",after.Unavailable)}
 count:=func(s telemetry,kind,op,outcome string)uint64{for _,v:=range s.HTTPAndWorkers.Series{if v.Kind==kind&&v.Operation==op&&v.Outcome==outcome{return v.Count}};return 0}
 for _,path:=range []string{"/api/products","/api/livestreams"}{
  if count(after,"http","GET "+path,"2xx")-count(before,"http","GET "+path,"2xx")!=20{t.Fatal("HTTP metrics count mismatch",path)}
 }
 if count(after,"ws_command","lives.list","2xx")-count(before,"ws_command","lives.list","2xx")!=5{t.Fatal("WS command metrics count mismatch")}
 report:=func(stage string,v any){b,e:=json.Marshal(v);if e!=nil{t.Fatal(e)};t.Logf("[baseline] %s %s",stage,b)}
 report("before",before);report("connected",during);report("after",after)
 for _,op:=range []string{"/api/products","/api/livestreams","ws:lives.list"}{report("client",describeBaseline(op,times[op]))}
 report("workload",map[string]any{"http_requests":40,"http_elapsed_seconds":elapsed,"http_completed_per_second":40/elapsed,"ws_commands":5,"products_seeded":20,"concurrency":1,"media_enabled":false})
}
