package utils

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestAccessTokenClaims(t *testing.T){
	t.Setenv("JWT_SECRET","access-claims-test")
	id,sid:=uuid.NewString(),uuid.NewString()
	raw,expiry,err:=GenerateAccessToken(id,sid,"user","test","",time.Now().Add(time.Minute))
	if err!=nil{t.Fatal(err)}
	claims,err:=ParseAccessToken(raw);if err!=nil||claims.Subject!=id||claims.SessionID!=sid||!claims.ExpiresAt.Time.Equal(expiry)||time.Until(expiry)>time.Minute{t.Fatal("invalid claims",err)}
	legacy,err:=jwt.NewWithClaims(jwt.SigningMethodHS256,jwt.MapClaims{"user_id":id,"exp":time.Now().Add(time.Hour).Unix()}).SignedString([]byte("access-claims-test"))
	if err!=nil{t.Fatal(err)}
	if _,err=ParseAccessToken(legacy);err==nil{t.Fatal("legacy token accepted")}
	t.Setenv("JWT_SECRET","wrong")
	if _,err=ParseAccessToken(raw);err==nil{t.Fatal("wrong signature accepted")}
}
