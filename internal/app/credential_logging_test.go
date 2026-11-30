package app

import (
	"bytes"
	"encoding/json"
	"livesteam_app/internal/audit"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
)

func TestCredentialLogging(t *testing.T) {
	defaultRateEnvironment(t)
	t.Chdir(t.TempDir())
	oldWriter, oldErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	oldRedis, oldHub := config.RedisClient, config.Realtime
	rdb := testsupport.RateLimitRedis(func(string) int64 { return 1 })
	var logs, auditLogs bytes.Buffer
	previousAudit:=audit.SwapLogger(audit.New(&auditLogs,60))
	t.Cleanup(func(){audit.SwapLogger(previousAudit)})
	gin.DefaultWriter, gin.DefaultErrorWriter = &logs, &logs
	config.RedisClient = rdb
	t.Cleanup(func() {
		if config.Realtime != nil && config.Realtime != oldHub { config.Realtime.Close() }
		config.RedisClient, config.Realtime = oldRedis, oldHub
		gin.DefaultWriter, gin.DefaultErrorWriter = oldWriter, oldErrorWriter
		rdb.Close()
	})
	r, err := newRouter()
	if err != nil { t.Fatal(err) }
	r.GET("/log-test", func(c *gin.Context) { panic("secret-panic-marker") })
	req := httptest.NewRequest("GET", "/log-test?token=secret-query-marker", nil)
	req.Header.Set("Authorization", "Bearer secret-auth-marker")
	req.Header.Set("Cookie", "session=secret-cookie-marker")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 500 { t.Fatalf("recovery returned %d", rec.Code) }
	if !strings.Contains(auditLogs.String(),"\"event\":\"handler_panic\""){t.Fatal("missing structured panic event")}
	for _, value := range []string{"secret-query-marker", "secret-auth-marker", "secret-cookie-marker", "secret-panic-marker"} {
		if strings.Contains(logs.String(), value) || strings.Contains(auditLogs.String(), value) || strings.Contains(rec.Body.String(), value) {
			t.Fatal("sensitive request or panic content exposed")
		}
	}
	// Rejected origins and invalid login input must generate safe event records.
	for _,tc:=range []struct{origin,body,event string;status int}{
		{"https://secret-origin-marker.invalid","{}","origin_rejected",403},
		{"","{\"password\":\"secret-password-marker\"}","login_failed",400},
	}{
		req:=httptest.NewRequest("POST","/api/users/login",strings.NewReader(tc.body))
		req.Header.Set("Content-Type","application/json")
		if tc.origin!=""{req.Header.Set("Origin",tc.origin)}
		rec:=httptest.NewRecorder();r.ServeHTTP(rec,req)
		if rec.Code!=tc.status{t.Fatalf("status %d want %d",rec.Code,tc.status)}
		if !strings.Contains(auditLogs.String(),"\"event\":\""+tc.event+"\""){t.Fatal("missing event",tc.event)}
	}
	if strings.Contains(auditLogs.String(),"secret-"){t.Fatal("credential or origin leaked to audit")}
	for _,line:=range strings.Split(strings.TrimSpace(auditLogs.String()),"\n"){
		var row map[string]any
		if err:=json.Unmarshal([]byte(line),&row);err!=nil||row["kind"]!="security_audit"{t.Fatal("invalid audit JSON",err)}
	}
}
