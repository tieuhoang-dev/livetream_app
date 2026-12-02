// Package observability records bounded, process-local telemetry. Labels must
// originate from static code or registered routes/commands, never client IDs.
package observability

import (
 "sort"
 "sync"
 "sync/atomic"
 "time"
)

const maxSeries=1024
var boundsMS=[...]int64{1,2,5,10,20,50,100,200,500,1000,2000,5000,10000,30000}
const bucketCount=15
type key struct{Kind,Operation,Outcome string}
type accumulator struct{
 count,sum,max atomic.Uint64
 buckets [bucketCount]atomic.Uint64
}
type Series struct{
 Kind string `json:"kind"`
 Operation string `json:"operation"`
 Outcome string `json:"outcome"`
 Count uint64 `json:"count"`
 SumMicros uint64 `json:"sum_us"`
 MaxMicros uint64 `json:"max_us"`
 Buckets [bucketCount]uint64 `json:"buckets"`
}
type Snapshot struct{
 BoundsMS []int64 `json:"bucket_upper_ms"`
 Series []Series `json:"series"`
 Dropped uint64 `json:"dropped_series_observations"`
}
type Registry struct{
 mu sync.RWMutex
 series map[key]*accumulator
 dropped atomic.Uint64
}
func New()*Registry{return &Registry{series:make(map[key]*accumulator)}}
var Default=New()

func Outcome(status int)string{
 switch{
 case status==429:return "429"
 case status==503:return "503"
 case status>=100&&status<200:return "1xx"
 case status>=200&&status<300:return "2xx"
 case status>=300&&status<400:return "3xx"
 case status>=400&&status<500:return "4xx"
 case status>=500&&status<600:return "5xx"
 default:return "other"
 }
}
func Result(err error)string{if err!=nil{return "error"};return "ok"}
func (r *Registry) Observe(kind,operation,outcome string,d time.Duration){
 k:=key{kind,operation,outcome}
 r.mu.RLock();a:=r.series[k];r.mu.RUnlock()
 if a==nil{
  r.mu.Lock();a=r.series[k]
  if a==nil{
   if len(r.series)>=maxSeries{r.dropped.Add(1);r.mu.Unlock();return}
   a=&accumulator{};r.series[k]=a
  }
  r.mu.Unlock()
 }
 if d<0{d=0}
 micros:=uint64(d/time.Microsecond)
 idx:=sort.Search(len(boundsMS),func(i int)bool{return d<=time.Duration(boundsMS[i])*time.Millisecond})
 a.buckets[idx].Add(1);a.sum.Add(micros)
 for old:=a.max.Load();micros>old&&!a.max.CompareAndSwap(old,micros);old=a.max.Load(){}
 a.count.Add(1)
}
// Counts and buckets are atomic individually, not a transactional snapshot
// under concurrent writes. Use settled snapshots for exact test assertions.
func(r *Registry) Snapshot()Snapshot{
 r.mu.RLock();defer r.mu.RUnlock()
 out:=Snapshot{BoundsMS:append([]int64(nil),boundsMS[:]...),Series:make([]Series,0,len(r.series)),Dropped:r.dropped.Load()}
 for k,a:=range r.series{
  s:=Series{Kind:k.Kind,Operation:k.Operation,Outcome:k.Outcome,Count:a.count.Load(),SumMicros:a.sum.Load(),MaxMicros:a.max.Load()}
  for i:=range s.Buckets{s.Buckets[i]=a.buckets[i].Load()}
  out.Series=append(out.Series,s)
 }
 sort.Slice(out.Series,func(i,j int)bool{a,b:=out.Series[i],out.Series[j];if a.Kind!=b.Kind{return a.Kind<b.Kind};if a.Operation!=b.Operation{return a.Operation<b.Operation};return a.Outcome<b.Outcome})
 return out
}
