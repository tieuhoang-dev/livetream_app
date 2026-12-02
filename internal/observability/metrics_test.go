package observability

import (
 "fmt"
 "net/http"
 "net/http/httptest"
 "strings"
 "sync"
 "testing"
 "time"

 "github.com/gin-gonic/gin"
)
func TestHistogramAndConcurrentObservations(t *testing.T){
 r:=New()
 durations:=[]time.Duration{time.Millisecond,2*time.Millisecond,5*time.Millisecond,31*time.Second}
 var wg sync.WaitGroup
 for i:=0;i<100;i++{wg.Add(1);go func(){defer wg.Done();for _,d:=range durations{r.Observe("http","GET /api/products","2xx",d)}}()}
 wg.Wait()
 s:=r.Snapshot()
 if len(s.Series)!=1||s.Dropped!=0{t.Fatal(s)}
 v:=s.Series[0]
 if v.Count!=400||v.SumMicros!=100*31008000||v.MaxMicros!=31000000||v.Buckets[0]!=100||v.Buckets[1]!=100||v.Buckets[2]!=100||v.Buckets[14]!=100{t.Fatal(v)}
}
func TestRegistryBound(t *testing.T){
 r:=New()
 for i:=0;i<maxSeries+2;i++{r.Observe("test",fmt.Sprint(i),"ok",0)}
 r.Observe("test","0","ok",0)
 s:=r.Snapshot()
 if len(s.Series)!=maxSeries||s.Dropped!=2||s.Series[0].Count!=2{t.Fatal("registry cardinality limit failed")}
}
func TestHTTPRouteTemplatesAndStatus(t *testing.T){
 r:=New();router:=gin.New();router.Use(HTTP(r))
 router.GET("/api/products/:id",func(c *gin.Context){c.Status(200)})
 router.GET("/api/ws",func(c *gin.Context){c.Status(101)})
 router.GET("/limited",func(c *gin.Context){c.Status(429)})
 for _,path:=range []string{"/api/products/secret-id-1?token=private-token","/api/products/secret-id-2","/private-unknown","/api/ws","/limited"}{
  router.ServeHTTP(httptest.NewRecorder(),httptest.NewRequest(http.MethodGet,path,nil))
 }
 s:=r.Snapshot()
 if len(s.Series)!=3{t.Fatal(s.Series)}
 var count uint64
 for _,v:=range s.Series{
  if strings.Contains(v.Operation,"secret")||strings.Contains(v.Operation,"private"){t.Fatal("raw request label")}
  if v.Operation=="GET /api/products/:id"{count=v.Count}
  if v.Operation=="GET /limited"&&v.Outcome!="429"{t.Fatal(v)}
 }
 if count!=2{t.Fatal("route template not aggregated")}
}
