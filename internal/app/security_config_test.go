package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
)

func securityEnv(t *testing.T){
	t.Helper()
	defaultRateEnvironment(t)
	for _,key:=range []string{"APP_ENV","GIN_MODE","ENABLE_TEST_STUDIO","SESSION_ALLOWED_ORIGINS","REDIS_ADDR","REDIS_TLS","REDIS_PRIVATE_NETWORK","REDIS_PASSWORD","REDIS_USERNAME","JWT_SECRET","LIVEKIT_URL","LIVEKIT_API_URL","LIVEKIT_API_KEY","LIVEKIT_API_SECRET","LIVE_ACTIVE_SELLER_LIMIT","LIVE_ACTIVE_GLOBAL_LIMIT","OBSERVABILITY_INTERVAL_SECONDS"}{t.Setenv(key,"")}
	t.Setenv("APP_ENV","test")
}

func TestProductionSecurityConfiguration(t *testing.T){
	securityEnv(t)
	t.Setenv("APP_ENV","production")
	t.Setenv("SESSION_ALLOWED_ORIGINS","https://frontend.example.invalid")
	t.Setenv("JWT_SECRET","fixture-Q8mD6xS4vE2rZ9pT3nK7aB5w")
	t.Setenv("REDIS_ADDR","redis.example.invalid:6380")
	t.Setenv("REDIS_TLS","true")
	t.Setenv("REDIS_PASSWORD","fixture-password")
	settings,err:=readSecuritySettings()
	if err!=nil||!settings.production||settings.studio{t.Fatal("valid production config rejected",err)}
	t.Setenv("LIVEKIT_URL","wss://media.example.invalid")
	t.Setenv("LIVEKIT_API_KEY","fixture-key")
	t.Setenv("LIVEKIT_API_SECRET","independent-media-Q9mA4tX8bC7vS2rZ6")
	if _,err:=readSecuritySettings();err!=nil{t.Fatal("valid media config rejected",err)}
	for _,tc:=range []struct{key,value string}{
		{"APP_ENV","prod"},
		{"ENABLE_TEST_STUDIO","true"},
		{"ENABLE_TEST_STUDIO","yes"},
		{"JWT_SECRET","short"},
		{"JWT_SECRET",strings.Repeat("a",64)},
		{"SESSION_ALLOWED_ORIGINS",""},
		{"SESSION_ALLOWED_ORIGINS","http://frontend.example.invalid"},
		{"SESSION_ALLOWED_ORIGINS","https://*.example.invalid"},
		{"REDIS_PASSWORD",""},
		{"REDIS_TLS","false"},
		{"TRUSTED_PROXIES","0.0.0.0/0"},
		{"API_RATE_GLOBAL_RATE","NaN"},
		{"WS_CONNECTION_IP_LIMIT","0"},
		{"CHAT_QUEUE_CAPACITY","0"},
		{"CHAT_QUEUE_WORKERS","33"},
		{"LIVEKIT_URL","ws://media.example.invalid"},
		{"LIVEKIT_API_URL","http://media.example.invalid"},
		{"LIVEKIT_API_SECRET","short"},
		{"LIVEKIT_API_KEY","devkey"},
		{"LIVE_ACTIVE_SELLER_LIMIT","0"},
		{"LIVE_ACTIVE_GLOBAL_LIMIT","1001"},
		{"OBSERVABILITY_INTERVAL_SECONDS","1"},
	}{
		t.Run(tc.key+"/"+tc.value,func(t *testing.T){
			t.Setenv(tc.key,tc.value)
			if _,err:=readSecuritySettings();err==nil{t.Fatal("invalid production configuration accepted")}
		})
	}
}

func TestInfrastructureRouterSecurity(t *testing.T){
	securityEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("APP_ENV","production")
	t.Setenv("SESSION_ALLOWED_ORIGINS","https://frontend.example.invalid")
	t.Setenv("JWT_SECRET","fixture-Q8mD6xS4vE2rZ9pT3nK7aB5w")
	t.Setenv("REDIS_ADDR","127.0.0.1:6379")
	t.Setenv("REDIS_PASSWORD","fixture")
	oldRedis,oldHub:=config.RedisClient,config.Realtime
	rdb:=testsupport.RateLimitRedis(func(string)int64{return 0})
	config.RedisClient=rdb
	t.Cleanup(func(){
		if config.Realtime!=nil&&config.Realtime!=oldHub{config.Realtime.Close()}
		config.RedisClient,config.Realtime=oldRedis,oldHub
		rdb.Close()
	})
	r,err:=newRouter();if err!=nil{t.Fatal(err)}
	call:=func(method,path,origin string)*httptest.ResponseRecorder{
		req:=httptest.NewRequest(method,"http://api.example.invalid"+path,nil)
		if origin!=""{req.Header.Set("Origin",origin)}
		if method=="OPTIONS"{req.Header.Set("Access-Control-Request-Method","POST");req.Header.Set("Access-Control-Request-Headers","authorization,x-session-request")}
		rec:=httptest.NewRecorder();r.ServeHTTP(rec,req);return rec
	}
	rec:=call("POST","/api/users/login","https://evil.invalid")
	if rec.Code!=403||rec.Header().Get("Access-Control-Allow-Origin")!=""{t.Fatal("disallowed origin accepted",rec.Code)}
	for key,value:=range map[string]string{"X-Content-Type-Options":"nosniff","X-Frame-Options":"DENY","Referrer-Policy":"no-referrer","Strict-Transport-Security":"max-age=31536000","Cache-Control":"no-store"}{
		if rec.Header().Get(key)!=value{t.Errorf("missing %s",key)}
	}
	if rec.Header().Get("Content-Security-Policy")==""{t.Fatal("missing CSP")}
	rec=call("OPTIONS","/api/users/refresh","https://frontend.example.invalid")
	if rec.Code!=204||rec.Header().Get("Access-Control-Allow-Origin")!="https://frontend.example.invalid"||rec.Header().Get("Access-Control-Allow-Credentials")!="true"{
		t.Fatal("allowed CORS preflight failed",rec.Code)
	}
	if got:=call("POST","/api/users/login","").Code;got!=429{t.Fatal("native request should reach rate limit",got)}
	if got:=call("POST","/api/users/login","https://api.example.invalid").Code;got!=403{t.Fatal("unconfigured public same-host origin",got)}
	if got:=call("GET","/teststudio/","").Code;got!=404{t.Fatal("production test studio exposed",got)}
	if err:=os.WriteFile("uploads/test.txt",[]byte("fixture"),0600);err!=nil{t.Fatal(err)}
	rec=call("GET","/uploads/test.txt","")
	if rec.Code!=200||rec.Header().Get("Cache-Control")=="no-store"{t.Fatal("static response cache changed",rec.Code)}
}

func TestWebSocketOriginHandshake(t *testing.T){
	securityEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("SESSION_ALLOWED_ORIGINS","https://frontend.example.invalid")
	oldRedis,oldHub:=config.RedisClient,config.Realtime
	rdb:=testsupport.RateLimitRedis(func(string)int64{return 1})
	config.RedisClient=rdb
	t.Cleanup(func(){
		if config.Realtime!=nil&&config.Realtime!=oldHub{config.Realtime.Close()}
		config.RedisClient,config.Realtime=oldRedis,oldHub
		rdb.Close()
	})
	r,err:=newRouter();if err!=nil{t.Fatal(err)}
	server:=httptest.NewServer(r);defer server.Close()
	url:="ws"+strings.TrimPrefix(server.URL,"http")+"/api/ws"
	for _,tc:=range []struct{origin string;allowed bool}{
		{"",true},{"https://frontend.example.invalid",true},{server.URL,true},{"https://evil.invalid",false},{"null",false},
	}{
		header:=http.Header{}
		if tc.origin!=""{header.Set("Origin",tc.origin)}
		conn,res,err:=websocket.DefaultDialer.Dial(url,header)
		if conn!=nil{conn.Close()}
		if tc.allowed && err!=nil{t.Fatalf("valid WS origin %q rejected: %v",tc.origin,err)}
		if !tc.allowed && (err==nil||res==nil||res.StatusCode!=403){t.Fatalf("invalid WS origin %q accepted",tc.origin)}
		if err!=nil&&res!=nil{res.Body.Close()}
	}
}
