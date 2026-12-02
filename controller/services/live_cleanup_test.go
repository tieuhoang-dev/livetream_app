package services
import("testing";"time")
func TestLiveCleanupDelay(t *testing.T){
 for _,tc:=range []struct{attempt int;want time.Duration}{{0,5*time.Second},{1,5*time.Second},{2,10*time.Second},{6,160*time.Second},{7,5*time.Minute},{1000000,5*time.Minute}}{
  if got:=cleanupDelay(tc.attempt);got!=tc.want{t.Fatal(tc.attempt,got,tc.want)}
 }
}
