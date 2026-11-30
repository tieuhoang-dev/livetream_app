package routes

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"livesteam_app/config"
	"livesteam_app/internal/testsupport"
	"livesteam_app/utils"
)

// No database is installed. Every protected route must reject at its last
// user quota before attempting account lookup, including endpoint quotas.
func TestProtectedRoutes(t *testing.T) {
	t.Setenv("JWT_SECRET", "protected-routes-test")
	oldDB, oldRedis, oldHub := config.DB, config.RedisClient, config.Realtime
	var calls []string
	var deny string
	client := testsupport.RateLimitRedis(func(key string) int64 {
		calls = append(calls, key)
		if strings.HasPrefix(key, "rate_limit:"+deny+":") {
			return 0
		}
		return 1
	})
	config.DB, config.RedisClient = nil, client
	t.Cleanup(func() {
		if config.Realtime != nil && config.Realtime != oldHub {
			config.Realtime.Close()
		}
		config.DB, config.RedisClient, config.Realtime = oldDB, oldRedis, oldHub
		client.Close()
	})
	r := gin.New()
	Setup(r)
	id := uuid.NewString()
	token, err := utils.GenerateJWT(id, "user", "test")
	if err != nil {
		t.Fatal(err)
	}
	param := regexp.MustCompile(`:[^/]+`)
	count := 0
	for _, route := range r.Routes() {
		path := route.Path
		var scopes []string
		switch {
		case path=="/api/users/logout"||path=="/api/users/logout-all"||strings.HasPrefix(path,"/api/users/sessions"):
			scopes=[]string{"session_user"}
		case strings.HasPrefix(path, "/api/users/me"):
			scopes = []string{"user_id"}
		case strings.HasPrefix(path, "/api/products") && route.Method != "GET":
			scopes = []string{"product_owner"}
		case strings.HasPrefix(path, "/api/orders"), strings.HasPrefix(path, "/api/sales"):
			scopes = []string{"orders_sales"}
			if strings.HasSuffix(path, "/pay") || strings.HasSuffix(path, "/refund") {
				scopes = append(scopes, "order_payment")
			} else if strings.HasSuffix(path, "/quote") {
				scopes = append(scopes, "order_quote")
			}
		case strings.HasPrefix(path, "/api/livestreams") && (route.Method != "GET" || strings.HasSuffix(path, "/pickup")):
			scopes = []string{"livestream"}
			if strings.HasSuffix(path, "/media-token") {
				scopes = append(scopes, "live_media")
			}
		case path == "/api/delivery/reverse-geocode":
			scopes = []string{"reverse_geocode"}
		default:
			continue
		}
		count++
		t.Run(route.Method+" "+path, func(t *testing.T) {
			send := func(bearer string) int {
				calls = nil
				req := httptest.NewRequest(route.Method, param.ReplaceAllString(path, id), nil)
				if bearer != "" {
					req.Header.Set("Authorization", "Bearer "+bearer)
				}
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				return rec.Code
			}
			userKeys := func() []string {
				var keys []string
				for _, key := range calls {
					if strings.HasSuffix(key, ":"+id) {
						keys = append(keys, key)
					}
				}
				return keys
			}
			deny = scopes[len(scopes)-1]
			if got := send(token); got != 429 {
				t.Fatalf("quota must reject before nil DB lookup: status=%d calls=%v", got, calls)
			}
			keys := userKeys()
			if len(keys) != len(scopes) {
				t.Fatalf("unexpected quotas: %v", keys)
			}
			for i, scope := range scopes {
				if keys[i] != "rate_limit:"+scope+":"+id {
					t.Fatalf("unexpected key/order: %v", keys)
				}
			}
			if got := send("invalid-token"); got != 401 || len(userKeys()) != 0 {
				t.Fatalf("invalid token consumed user quota: status=%d calls=%v", got, calls)
			}
			deny = "unused"
			if path=="/api/products/images"||strings.HasPrefix(path,"/api/users/")||strings.HasSuffix(path,"/pay")||strings.HasSuffix(path,"/refund")||strings.HasSuffix(path,"/media-token")||(strings.HasSuffix(path,"/shipping-settings")&&route.Method=="PUT"){
				if got:=send(token);got!=503{t.Fatalf("sensitive route must fail closed without DB: %d",got)}
			}
		})
	}
	if count != 33 {
		t.Fatalf("tested %d protected routes, want 33", count)
	}
}
