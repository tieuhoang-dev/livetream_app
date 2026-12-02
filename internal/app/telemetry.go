package app

import (
 "context"
 "database/sql"
 "encoding/json"
 "errors"
 "log"
 "os"
 "runtime"
 "runtime/metrics"
 "strconv"
 "time"

 "livesteam_app/controller/services"
 "livesteam_app/internal/observability"
 "livesteam_app/internal/realtime"
)

func telemetryInterval()(time.Duration,error){
 raw:=os.Getenv("OBSERVABILITY_INTERVAL_SECONDS")
 if raw==""||raw=="0"{return 0,nil}
 n,err:=strconv.Atoi(raw)
 if err!=nil||n<5||n>300{return 0,errors.New("OBSERVABILITY_INTERVAL_SECONDS must be 0 or 5..300")}
 return time.Duration(n)*time.Second,nil
}
type goRuntime struct{
 Goroutines int `json:"goroutines"`
 GOMAXPROCS int `json:"gomaxprocs"`
 HeapAlloc uint64 `json:"heap_alloc_bytes"`
 HeapSys uint64 `json:"heap_sys_bytes"`
 Sys uint64 `json:"go_sys_bytes"`
 NumGC uint32 `json:"num_gc"`
 GCPauseSeconds float64 `json:"gc_pause_seconds_total"`
 CPUCapacitySeconds float64 `json:"go_cpu_capacity_seconds_total"`
 CPUIdleSeconds float64 `json:"go_cpu_idle_seconds_total"`
}
type redisPool struct{
 Total uint64 `json:"total"`
 Idle uint64 `json:"idle"`
 Hits uint64 `json:"hits_total"`
 Misses uint64 `json:"misses_total"`
 Timeouts uint64 `json:"timeouts_total"`
}
type queueGauges struct{
 StreamEntries int64 `json:"stream_entries"`
 DeadLetters int64 `json:"dead_letters"`
}
type liveGauges struct{
 Active int64 `json:"active"`
 CleanupPending int64 `json:"cleanup_pending"`
 CleanupDue int64 `json:"cleanup_due"`
 OldestDueLagSeconds int64 `json:"oldest_due_lag_seconds"`
}
type telemetry struct{
 Kind string `json:"kind"`
 At time.Time `json:"at"`
 Runtime goRuntime `json:"runtime"`
 HTTPAndWorkers observability.Snapshot `json:"counters"`
 WSActive int `json:"ws_active_local"`
 SQL *sql.DBStats `json:"mysql_pool,omitempty"`
 Redis *redisPool `json:"redis_pool,omitempty"`
 Queue *queueGauges `json:"chat_queue,omitempty"`
 Lives *liveGauges `json:"livestreams,omitempty"`
 Unavailable []string `json:"unavailable"`
}
func collectTelemetry(parent context.Context,s *storage,hub *realtime.Service)telemetry{
 snap:=telemetry{Kind:"observability",At:time.Now().UTC(),Unavailable:[]string{},HTTPAndWorkers:observability.Default.Snapshot()}
 var mem runtime.MemStats;runtime.ReadMemStats(&mem)
 snap.Runtime=goRuntime{Goroutines:runtime.NumGoroutine(),GOMAXPROCS:runtime.GOMAXPROCS(0),HeapAlloc:mem.HeapAlloc,HeapSys:mem.HeapSys,Sys:mem.Sys,NumGC:mem.NumGC,GCPauseSeconds:float64(mem.PauseTotalNs)/1e9}
 samples:=[]metrics.Sample{{Name:"/cpu/classes/total:cpu-seconds"},{Name:"/cpu/classes/idle:cpu-seconds"}}
 metrics.Read(samples)
 if samples[0].Value.Kind()==metrics.KindFloat64{snap.Runtime.CPUCapacitySeconds=samples[0].Value.Float64()}
 if samples[1].Value.Kind()==metrics.KindFloat64{snap.Runtime.CPUIdleSeconds=samples[1].Value.Float64()}
 if hub!=nil{snap.WSActive=hub.ActiveConnections()}
 if s.sql!=nil{
  stats:=s.sql.Stats();snap.SQL=&stats
  ctx,cancel:=context.WithTimeout(parent,2*time.Second)
  var v liveGauges
  // Read-only, indexed by status and cleanup state. No IDs or content.
  err:=s.sql.QueryRowContext(ctx,"SELECT COUNT(*) FROM livestreams WHERE status='start'").Scan(&v.Active)
  if err==nil{err=s.sql.QueryRowContext(ctx,`SELECT COUNT(*),COALESCE(SUM(media_cleanup_due_at IS NULL OR media_cleanup_due_at<=UTC_TIMESTAMP(3)),0),COALESCE(MAX(GREATEST(0,TIMESTAMPDIFF(SECOND,COALESCE(media_cleanup_due_at,ended_at,started_at),UTC_TIMESTAMP(3)))),0) FROM livestreams WHERE status='end' AND media_cleanup_done_at IS NULL`).Scan(&v.CleanupPending,&v.CleanupDue,&v.OldestDueLagSeconds)}
  cancel()
  if err==nil{snap.Lives=&v}else{snap.Unavailable=append(snap.Unavailable,"livestream_gauges")}
 }else{snap.Unavailable=append(snap.Unavailable,"mysql_pool","livestream_gauges")}
 if s.redis!=nil{
  p:=s.redis.PoolStats();snap.Redis=&redisPool{Total:uint64(p.TotalConns),Idle:uint64(p.IdleConns),Hits:uint64(p.Hits),Misses:uint64(p.Misses),Timeouts:uint64(p.Timeouts)}
  ctx,cancel:=context.WithTimeout(parent,2*time.Second)
  pipe:=s.redis.Pipeline()
  q:=pipe.XLen(ctx,services.ChatStream);dlq:=pipe.XLen(ctx,services.ChatDeadLetterStream)
  _,err:=pipe.Exec(ctx);cancel()
  if err==nil{snap.Queue=&queueGauges{q.Val(),dlq.Val()}}else{snap.Unavailable=append(snap.Unavailable,"chat_queue")}
 }else{snap.Unavailable=append(snap.Unavailable,"redis_pool","chat_queue")}
 return snap
}
func startTelemetry(parent context.Context,s *storage,hub *realtime.Service)func(){
 interval,_:=telemetryInterval() // validated before storage startup
 if interval==0{return func(){}}
 ctx,cancel:=context.WithCancel(parent);done:=make(chan struct{})
 go func(){
  defer close(done)
  tick:=time.NewTicker(interval);defer tick.Stop()
  for{select{case <-ctx.Done():return;case <-tick.C:
   b,err:=json.Marshal(collectTelemetry(ctx,s,hub))
   if err==nil&&ctx.Err()==nil{log.Print(string(b))}
  }}
 }()
 return func(){cancel();<-done}
}
