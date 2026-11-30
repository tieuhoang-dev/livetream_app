package middlewares

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"livesteam_app/models"
	"livesteam_app/utils"
)

func TestAuthChain(t *testing.T) {
	const secret = "auth-test-secret"
	t.Setenv("JWT_SECRET", secret)
	id := uuid.New()
	sign := func(method jwt.SigningMethod, key string, claims jwt.MapClaims) string {
		t.Helper()
		raw, err := jwt.NewWithClaims(method, claims).SignedString([]byte(key))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	claims := func(id string, expiry time.Time) jwt.MapClaims {
		return jwt.MapClaims{"user_id": id, "sub":id,"sid":uuid.NewString(),"jti":uuid.NewString(),"iss":utils.AccessIssuer,"aud":utils.AccessAudience,"iat":time.Now().Add(-time.Second).Unix(),"exp": expiry.Unix(), "username": "stale", "role": "admin"}
	}
	valid := sign(jwt.SigningMethodHS256, secret, claims(id.String(), time.Now().Add(4*time.Minute)))
	cases := []struct {
		name, token string
		reject      bool
		loadErr     error
		want        int
		limitCalls, dbCalls int
	}{
		{name: "missing", want: 401},
		{name: "bad signature", token: sign(jwt.SigningMethodHS256, "wrong", claims(id.String(), time.Now().Add(4*time.Minute))), want: 401},
		{name: "wrong algorithm", token: sign(jwt.SigningMethodHS384, secret, claims(id.String(), time.Now().Add(4*time.Minute))), want: 401},
		{name: "expired", token: sign(jwt.SigningMethodHS256, secret, claims(id.String(), time.Now().Add(-time.Hour))), want: 401},
		{name: "missing expiry", token: sign(jwt.SigningMethodHS256, secret, jwt.MapClaims{"user_id": id.String()}), want: 401},
		{name: "bad UUID", token: sign(jwt.SigningMethodHS256, secret, claims("not-a-uuid", time.Now().Add(4*time.Minute))), want: 401},
		{name: "nil UUID", token: sign(jwt.SigningMethodHS256, secret, claims(uuid.Nil.String(), time.Now().Add(4*time.Minute))), want: 401},
		{name: "limited before lookup", token: valid, reject: true, want: 429, limitCalls: 1},
		{name: "account rejected", token: valid, loadErr: errors.New("User is not active"), want: 401, limitCalls: 1, dbCalls: 1},
		{name: "account missing", token: valid, loadErr: errors.New("User not found"), want: 401, limitCalls: 1, dbCalls: 1},
		{name: "account unverified", token: valid, loadErr: errors.New("User not verified"), want: 401, limitCalls: 1, dbCalls: 1},
		{name: "allowed", token: valid, want: 204, limitCalls: 1, dbCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limits, lookups := 0, 0
			load := func(_ context.Context, got uuid.UUID) (*models.User, error) {
				lookups++
				if got != id || limits != 1 {
					t.Fatalf("lookup identity/order: %v, limits=%d", got, limits)
				}
				if tc.loadErr != nil {
					return nil, tc.loadErr
				}
				return &models.User{ID: id.String(), Username: "current", Role: "user", IsVerified: true, Status: "active"}, nil
			}
			limit := func(c *gin.Context) {
				limits++
				if VerifiedUserIdentifier(c) != id.String() || UserIdentifier(c) != "" {
					t.Fatal("token identity must be available, account identity must not")
				}
				if tc.reject {
					c.AbortWithStatus(429)
					return
				}
				c.Next()
			}
			r := gin.New()
			r.GET("/", append(authenticatedHandlers(load, limit), func(c *gin.Context) {
				value, ok := c.Get("user")
				user, typed := value.(models.User)
				if !ok || !typed || user.Role != "user" || c.GetString("username") != "current" || UserIdentifier(c) != id.String() {
					t.Fatal("controller did not receive validated account")
				}
				c.Status(204)
			})...)
			req := httptest.NewRequest("GET", "/", nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.want || limits != tc.limitCalls || lookups != tc.dbCalls {
				t.Fatalf("status=%d limits=%d lookups=%d; want %d %d %d", rec.Code, limits, lookups, tc.want, tc.limitCalls, tc.dbCalls)
			}
		})
	}
}

func TestAuthVerifiedIdentifierRejectsUntrustedContext(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set("userID", uuid.New())
	c.Set(verifiedTokenKey, "fake")
	if VerifiedUserIdentifier(c) != "" {
		t.Fatal("unverified context accepted")
	}
}

func TestStatelessAccess(t *testing.T){
	t.Setenv("JWT_SECRET","stateless-test-key")
	id:=uuid.NewString()
	raw,err:=utils.GenerateJWT(id,"user","test");if err!=nil{t.Fatal(err)}
	r:=gin.New()
	r.GET("/",append(AuthenticatedHandlers(),func(c *gin.Context){
		if UserIdentifier(c)!=id||SessionIdentifier(c)==""{t.Fatal("missing signed identity")}
		c.Status(204)
	})...)
	req:=httptest.NewRequest("GET","/",nil);req.Header.Set("Authorization","Bearer "+raw)
	rec:=httptest.NewRecorder();r.ServeHTTP(rec,req);if rec.Code!=204{t.Fatalf("stateless auth: %d",rec.Code)}
	rec=httptest.NewRecorder();r.ServeHTTP(rec,httptest.NewRequest("GET","/?token="+raw,nil));if rec.Code!=401{t.Fatal("query token accepted")}
}
