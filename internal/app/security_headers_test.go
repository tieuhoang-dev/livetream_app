package app

import (
	"net/http/httptest"
	"testing"

	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
)

func TestSecurityHeadersAndStudioGate(t *testing.T){
	defaultRateEnvironment(t)
	t.Chdir(t.TempDir())
	t.Setenv("ENABLE_TESTSTUDIO","false")
	t.Setenv("ENABLE_HSTS","true")
	oldRedis,oldHub:=config.RedisClient,config.Realtime
	rdb:=testsupport.RateLimitRedis(func(string)int64{return 1})
	config.RedisClient=rdb
	t.Cleanup(func(){if config.Realtime!=nil&&config.Realtime!=oldHub{config.Realtime.Close()};config.RedisClient,config.Realtime=oldRedis,oldHub;rdb.Close()})
	r,err:=newRouter();if err!=nil{t.Fatal(err)}
	rec:=httptest.NewRecorder()
	r.ServeHTTP(rec,httptest.NewRequest("GET","/teststudio/",nil))
	if rec.Code!=404{t.Fatalf("Studio enabled: %d",rec.Code)}
	for _,key:=range []string{"X-Content-Type-Options","X-Frame-Options","Referrer-Policy","Strict-Transport-Security"}{
		if rec.Header().Get(key)==""{t.Fatalf("missing %s",key)}
	}
	rec=httptest.NewRecorder();r.ServeHTTP(rec,httptest.NewRequest("GET","/unknown",nil))
	if rec.Header().Get("Content-Security-Policy")==""{t.Fatal("missing CSP")}
}
