package app

import (
	"errors"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"livesteam_app/config"
	"livesteam_app/internal/security"
	"livesteam_app/internal/wslease"
)

type securitySettings struct {
	production bool
	studio bool
	origins security.OriginPolicy
}

func readSecuritySettings() (securitySettings,error) {
	mode:=strings.TrimSpace(os.Getenv("APP_ENV"))
	switch mode {case "", "development","test","production": default:return securitySettings{},errors.New("APP_ENV must be development, test or production")}
	prod:=security.Production()
	p,err:=security.OriginsFromEnv();if err!=nil{return securitySettings{},err}
	studio:=false
	switch os.Getenv("ENABLE_TEST_STUDIO") {
	case "", "false":
	case "true":studio=true
	default:return securitySettings{},errors.New("ENABLE_TEST_STUDIO must be true or false")
	}
	if prod && studio {return securitySettings{},errors.New("Test Studio cannot be enabled in production")}
	if prod {
		secret:=os.Getenv("JWT_SECRET")
		distinct:=map[byte]bool{}
		for i:=0;i<len(secret);i++ {distinct[secret[i]]=true}
		lower:=strings.ToLower(secret)
		if len(secret)<32||len(distinct)<12||strings.Contains(lower,"secret key for jwt")||strings.Contains(lower,"change-me")||strings.Contains(lower,"changeme") {
			return securitySettings{},errors.New("production JWT_SECRET must be a strong random secret of at least 32 bytes")
		}
	}
	if _,err:=telemetryInterval();err!=nil{return securitySettings{},err}
	if _,err:=config.ReadLiveLimits();err!=nil{return securitySettings{},err}
	if _,err:=config.ReadLiveKitSettings(prod);err!=nil{return securitySettings{},err}
	if _,err:=config.RedisOptions(prod);err!=nil{return securitySettings{},err}
	if _,err:=config.OTPGlobalDailyLimit();err!=nil{return securitySettings{},err}
	if _,err:=wslease.FromEnv();err!=nil{return securitySettings{},err}
	if _,err:=config.ReadChatQueueLimits();err!=nil{return securitySettings{},err}
	// Validate existing proxy and rate-limit configuration before opening storage.
	if err:=configureTrustedProxies(gin.New(),os.Getenv("TRUSTED_PROXIES"));err!=nil{return securitySettings{},err}
	if _,err:=readBucketPolicy("API_RATE_IP",bucketPolicy{60,15});err!=nil{return securitySettings{},err}
	if _,err:=readBucketPolicy("API_RATE_GLOBAL",bucketPolicy{200,100});err!=nil{return securitySettings{},err}
	return securitySettings{production:prod,studio:studio,origins:p},nil
}
