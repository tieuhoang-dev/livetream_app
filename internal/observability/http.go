package observability

import (
 "time"
 "github.com/gin-gonic/gin"
)
func HTTP(r *Registry)gin.HandlerFunc{
 return func(c *gin.Context){
  start:=time.Now()
  c.Next()
  route:=c.FullPath()
  if route==""{route="_unmatched"}
  method:=c.Request.Method
  switch method{case "GET","POST","PUT","PATCH","DELETE","OPTIONS","HEAD":default:method="OTHER"}
  status:=c.Writer.Status()
  // A successful upgraded socket holds the Gin handler for its lifetime.
  // Never report that lifetime as HTTP request latency; realtime owns it.
  if route=="/api/ws"&&status<400{return}
  r.Observe("http",method+" "+route,Outcome(status),time.Since(start))
 }
}
