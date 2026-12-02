//go:build stressload

package websocket

import ("os";"path/filepath";"strings")

// Not part of the normal application build. Only the isolated subprocess
// started by the stress test enables these higher test quotas.
func init() {
 name:=strings.ToLower(filepath.Base(os.Args[0]))
 if !strings.HasSuffix(name,".test")&&!strings.HasSuffix(name,".test.exe"){return}
 if os.Getenv("APP_ENV")!="test" || os.Getenv("TEST_STRESS_CHILD")!="1" {return}
 benchmarkMessagePolicy=func(p messagePolicy)messagePolicy{
  switch p.scope{
  case "ws_global":p.capacity=100000;p.rate=100000
  case "ws_chat","ws_comments","ws_user":p.capacity=120;p.rate=60
  }
  return p
 }
}
