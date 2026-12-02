package config
import "testing"
func TestLiveLimits(t *testing.T){
 t.Setenv("LIVE_ACTIVE_SELLER_LIMIT","")
 t.Setenv("LIVE_ACTIVE_GLOBAL_LIMIT","")
 if v,e:=ReadLiveLimits();e!=nil||v.PerSeller!=32||v.Global!=100{t.Fatal(v,e)}
 t.Setenv("LIVE_ACTIVE_SELLER_LIMIT","2");t.Setenv("LIVE_ACTIVE_GLOBAL_LIMIT","3")
 if v,e:=ReadLiveLimits();e!=nil||v.PerSeller!=2||v.Global!=3{t.Fatal(v,e)}
 for _,tc:=range []struct{k,v string}{{"LIVE_ACTIVE_SELLER_LIMIT","0"},{"LIVE_ACTIVE_SELLER_LIMIT","4"},{"LIVE_ACTIVE_GLOBAL_LIMIT","1001"},{"LIVE_ACTIVE_GLOBAL_LIMIT","1"},{"LIVE_ACTIVE_GLOBAL_LIMIT","NaN"}}{
  t.Run(tc.k+tc.v,func(t *testing.T){t.Setenv(tc.k,tc.v);if _,e:=ReadLiveLimits();e==nil{t.Fatal("invalid limit accepted")}})
 }
}
