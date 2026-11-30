package controllers

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"livesteam_app/internal/session"
	"livesteam_app/middlewares"
)

const refreshCookie = "livemart_refresh"

func sessionOriginAllowed(c *gin.Context) bool {
	origin:=c.GetHeader("Origin")
	if origin=="" { return c.GetHeader("Sec-Fetch-Site")!="cross-site" }
	u,err:=url.Parse(origin)
	if err!=nil||u.User!=nil||u.Path!=""||u.RawQuery!=""||u.Fragment!=""||(u.Scheme!="https"&&u.Scheme!="http"){return false}
	if strings.EqualFold(u.Host,c.Request.Host) && (u.Scheme=="https"||c.Request.TLS==nil) {return true}
	for _,v:=range strings.Split(os.Getenv("SESSION_ALLOWED_ORIGINS"),","){
		if origin==strings.TrimSpace(v){return true}
	}
	return false
}
func setRefreshCookie(c *gin.Context,raw string,expiry time.Time){
	maxAge:=int(time.Until(expiry).Seconds());if raw==""||maxAge<1{maxAge=-1}
	http.SetCookie(c.Writer,&http.Cookie{Name:refreshCookie,Value:raw,Path:"/api/users",HttpOnly:true,Secure:true,SameSite:http.SameSiteStrictMode,MaxAge:maxAge,Expires:expiry})
}
func clearRefreshCookie(c *gin.Context){setRefreshCookie(c,"",time.Unix(1,0))}
func writeSessionPair(c *gin.Context,p session.Pair){
	c.Header("Cache-Control","no-store")
	setRefreshCookie(c,p.Refresh,p.SessionExpiry)
	c.JSON(200,gin.H{"status":"success","token":p.Access,"access_token":p.Access,"expires_at":p.AccessExpiry,"session_id":p.SessionID})
}
func Refresh(c *gin.Context){
	c.Header("Cache-Control","no-store")
	if !sessionOriginAllowed(c)||c.GetHeader("X-Session-Request")!="1"{c.JSON(403,gin.H{"error":"origin_not_allowed"});return}
	raw,err:=c.Cookie(refreshCookie);if err!=nil{writeServiceError(c,session.ErrInvalid);return}
	pair,err:=session.Rotate(c.Request.Context(),raw)
	if err!=nil{if err==session.ErrInvalid{clearRefreshCookie(c)};writeServiceError(c,err);return}
	writeSessionPair(c,pair)
}
func ListSessions(c *gin.Context){
	c.Header("Cache-Control","no-store")
	id,ok:=currentUserID(c);if !ok{return}
	rows,err:=session.List(c.Request.Context(),id);if err!=nil{writeServiceError(c,err);return}
	c.JSON(200,gin.H{"data":rows,"current_session_id":middlewares.SessionIdentifier(c)})
}
func revoke(c *gin.Context,target string){
	c.Header("Cache-Control","no-store")
	if !sessionOriginAllowed(c){c.JSON(403,gin.H{"error":"origin_not_allowed"});return}
	id,ok:=currentUserID(c);if !ok{return}
	sid:=middlewares.SessionIdentifier(c)
	if sid==""{writeServiceError(c,session.ErrInvalid);return}
	if err:=session.Revoke(c.Request.Context(),id,sid,target);err!=nil{writeServiceError(c,err);return}
	if target==""||target==sid{clearRefreshCookie(c)}
	c.Status(204)
}
func Logout(c *gin.Context){revoke(c,middlewares.SessionIdentifier(c))}
func LogoutAll(c *gin.Context){revoke(c,"")}
func DeleteSession(c *gin.Context){if validID(c,"id"){revoke(c,c.Param("id"))}}
