package app
import(
 "context"
 "encoding/json"
 "testing"
 "time"
)
func TestTelemetryInterval(t *testing.T){
 for _,tc:=range []struct{value string;want time.Duration;valid bool}{{"",0,true},{"0",0,true},{"5",5*time.Second,true},{"300",300*time.Second,true},{"4",0,false},{"301",0,false},{"NaN",0,false},{"-1",0,false}}{
  t.Run(tc.value,func(t *testing.T){t.Setenv("OBSERVABILITY_INTERVAL_SECONDS",tc.value);d,e:=telemetryInterval();if (e==nil)!=tc.valid||d!=tc.want{t.Fatal(d,e)}})
 }
}
func TestTelemetryUnavailableIsNotZero(t *testing.T){
 s:=collectTelemetry(context.Background(),&storage{},nil)
 if s.Queue!=nil||s.Lives!=nil||s.SQL!=nil||s.Redis!=nil||len(s.Unavailable)!=4||s.Runtime.Goroutines<1{t.Fatal("invalid unavailable sample",s)}
 if _,e:=json.Marshal(s);e!=nil{t.Fatal(e)}
}
