package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
	"livesteam_app/models"
	"livesteam_app/routes"
	"livesteam_app/internal/session"
)

func TestSessionHTTPIntegration(t *testing.T){
	dsn:=os.Getenv("TEST_MYSQL_DSN");if dsn==""{t.Skip("set TEST_MYSQL_DSN")}
	t.Setenv("JWT_SECRET","session-http-test-only")
	t.Setenv("SESSION_ALLOWED_ORIGINS","")
	db,err:=gorm.Open(mysql.Open(dsn),&gorm.Config{DisableForeignKeyConstraintWhenMigrating:true,Logger:logger.Default.LogMode(logger.Silent)})
	if err!=nil{t.Fatal(err)}
	sqlDB,err:=db.DB();if err!=nil{t.Fatal(err)}
	t.Cleanup(func(){sqlDB.Close()})
	if err=models.MigrateAll(db);err!=nil{t.Fatal(err)}
	oldDB,oldRedis,oldHub:=config.DB,config.RedisClient,config.Realtime
	rdb:=testsupport.RateLimitRedis(func(string)int64{return 1})
	config.DB,config.RedisClient=db,rdb
	t.Cleanup(func(){if config.Realtime!=nil&&config.Realtime!=oldHub{config.Realtime.Close()};config.DB,config.RedisClient,config.Realtime=oldDB,oldRedis,oldHub;rdb.Close()})
	id:=uuid.NewString()
	pw:="session-test-password-123"
	hash,err:=bcrypt.GenerateFromPassword([]byte(pw),bcrypt.MinCost);if err!=nil{t.Fatal(err)}
	u:=models.User{ID:id,Username:id,Email:id+"@example.invalid",PasswordHash:string(hash),Role:"user",IsVerified:true,Status:"active"}
	if err=db.Create(&u).Error;err!=nil{t.Fatal(err)}
	t.Cleanup(func(){db.Exec("DELETE FROM refresh_tokens WHERE session_id IN (SELECT id FROM sessions WHERE user_id = ?)",id);db.Where("user_id = ?",id).Delete(&models.Session{});db.Where("id = ?",id).Delete(&models.User{})})
	r:=gin.New();routes.Setup(r)
	call:=func(method,path,access,origin string,cookie *http.Cookie,body gin.H,want int)*httptest.ResponseRecorder{
		t.Helper()
		data,_:=json.Marshal(body);req:=httptest.NewRequest(method,path,bytes.NewReader(data))
		req.Header.Set("Content-Type","application/json")
		req.Header.Set("X-Session-Request","1")
		if access!=""{req.Header.Set("Authorization","Bearer "+access)}
		if origin!=""{req.Header.Set("Origin",origin)}
		if cookie!=nil{req.AddCookie(cookie)}
		rec:=httptest.NewRecorder();r.ServeHTTP(rec,req)
		if rec.Code!=want{t.Fatalf("%s %s status=%d want=%d body=%s",method,path,rec.Code,want,rec.Body.String())}
		return rec
	}
	getPair:=func(rec *httptest.ResponseRecorder)(string,*http.Cookie){
		t.Helper();var out map[string]any
		if err:=json.Unmarshal(rec.Body.Bytes(),&out);err!=nil{t.Fatal(err)}
		access,ok:=out["access_token"].(string);if !ok||access==""{t.Fatal("missing access")}
		if out["token"]!=access||out["refresh_token"]!=nil||rec.Header().Get("Cache-Control")!="no-store"{t.Fatal("unexpected token response")}
		for _,cookie:=range rec.Result().Cookies(){if cookie.Name=="livemart_refresh"{
			if !cookie.HttpOnly||!cookie.Secure||cookie.SameSite!=http.SameSiteStrictMode||cookie.Domain!=""||cookie.Path!="/api/users"||strings.Contains(rec.Body.String(),cookie.Value){t.Fatal("unsafe refresh cookie")}
			return access,cookie
		}}
		t.Fatal("missing cookie");return "",nil
	}
	login:=func()(string,*http.Cookie){return getPair(call("POST","/api/users/login","","",nil,gin.H{"email":u.Email,"password":pw},200))}
	access,first:=login()
	call("POST","/api/users/refresh","","https://untrusted.invalid",first,nil,403)
	next,second:=getPair(call("POST","/api/users/refresh","","",first,nil,200))
	if first.Value==second.Value{t.Fatal("refresh not rotated")}
	call("GET","/api/users/sessions",next,"",nil,nil,200)
	call("POST","/api/users/refresh","","",first,nil,401)
	call("GET","/api/users/sessions",access,"",nil,nil,401)
	t.Run("revoked access cannot use any private route",func(t *testing.T){
		param:=regexp.MustCompile(`:[^/]+`)
		n:=0
		for _,route:=range r.Routes(){
			path:=route.Path
			private:=strings.HasPrefix(path,"/api/users/me")||path=="/api/users/logout"||path=="/api/users/logout-all"||strings.HasPrefix(path,"/api/users/sessions")||
				strings.HasPrefix(path,"/api/orders")||strings.HasPrefix(path,"/api/sales")||
				(strings.HasPrefix(path,"/api/products")&&route.Method!="GET")||
				(strings.HasPrefix(path,"/api/livestreams")&&(route.Method!="GET"||strings.HasSuffix(path,"/pickup")))||
				path=="/api/delivery/reverse-geocode"
			if !private{continue}
			n++
			t.Run(route.Method+" "+path,func(t *testing.T){
				call(route.Method,param.ReplaceAllString(path,id),access,"",nil,nil,401)
			})
		}
		if n!=33{t.Fatalf("covered %d routes, want 33",n)}
		call("GET","/api/products",access,"",nil,nil,200)
	})
	call("POST","/api/users/refresh","","",second,nil,401)
	access,first=login()
	call("POST","/api/users/logout",access,"",first,nil,204)
	call("POST","/api/users/refresh","","",first,nil,401)
	access,first=login();other,otherCookie:=login()
	t.Run("inactive account denied before resource lookup",func(t *testing.T){
		if err:=db.Model(&models.User{}).Where("id = ?",id).Update("status","disabled").Error;err!=nil{t.Fatal(err)}
		defer func(){if err:=db.Model(&models.User{}).Where("id = ?",id).Update("status","active").Error;err!=nil{t.Fatal(err)}}()
		call("GET","/api/orders",access,"",nil,nil,401)
		call("POST","/api/products",access,"",nil,gin.H{},401)
		call("GET","/api/sales/shipping-settings",other,"",nil,nil,401)
	})
	t.Run("private websocket command rejects missed revocation",func(t *testing.T){
		p,err:=session.Create(context.Background(),u,"127.0.0.1","ws-fixture");if err!=nil{t.Fatal(err)}
		srv:=httptest.NewServer(r);defer srv.Close()
		ws:=dialRealtime(t,srv.URL,p.Access);defer ws.conn.Close()
		ws.subscribe(t,"orders.subscribe",gin.H{})
		// Change SQL directly, deliberately bypassing local and pubsub notification.
		if err=db.Model(&models.Session{}).Where("id = ?",p.SessionID).Update("revoked_at",time.Now()).Error;err!=nil{t.Fatal(err)}
		ws.command(t,"chat.send",gin.H{"receiver_id":id,"message_type":"text","content":"must not queue"},401)
		ws.command(t,"shipping.status",gin.H{},401)
	})
	otpHash,err:=bcrypt.GenerateFromPassword([]byte("123456"),bcrypt.MinCost);if err!=nil{t.Fatal(err)}
	if err=db.Model(&models.User{}).Where("id = ?",id).Updates(map[string]any{"password_reset_code_hash":string(otpHash),"password_reset_expires_at":time.Now().Add(time.Minute)}).Error;err!=nil{t.Fatal(err)}
	call("POST","/api/users/password/reset","","",nil,gin.H{"email":u.Email,"code":"123456","new_password":"new-session-password-123"},200)
	for _,cookie:=range []*http.Cookie{first,otherCookie}{call("POST","/api/users/refresh","","",cookie,nil,401)}
	for _,token:=range []string{access,other}{call("GET","/api/users/sessions",token,"",nil,nil,401)}
	rows,err:=session.List(context.Background(),id);if err!=nil||len(rows)!=0{t.Fatal(fmt.Sprintf("password reset sessions: %d %v",len(rows),err))}
}
