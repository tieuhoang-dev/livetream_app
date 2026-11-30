package middlewares

import (
	"github.com/gin-gonic/gin"
	"livesteam_app/internal/audit"
)
const auditRecordedKey = "middlewares.securityAuditRecorded"

// MarkSecurityAudit prevents generic response logging from duplicating a
// specific security event. Only the server sets this Gin context key.
func MarkSecurityAudit(c *gin.Context){c.Set(auditRecordedKey,true)}
func AuditFields(c *gin.Context,scope string,status int)audit.Fields{
	return audit.Fields{IP:c.ClientIP(),UserID:VerifiedUserIdentifier(c),SessionID:SessionIdentifier(c),Scope:scope,Status:status}
}
func SecurityAudit()gin.HandlerFunc{
	return func(c *gin.Context){
		c.Next()
		if c.GetBool(auditRecordedKey){return}
		status:=c.Writer.Status()
		event:=audit.Event("")
		switch status{
		case 401,403:event=audit.AccessDenied
		case 413:event=audit.BodyRejected
		case 429:event=audit.RateLimit
		case 503:event=audit.DependencyUnavailable
		}
		// Fixed registered route templates, never arbitrary request URLs.
		if c.FullPath()=="/api/users/login"&&status>=400&&status<500&&status!=429{event=audit.LoginFailed}
		if event!=""{audit.Record(event,AuditFields(c,"http",status))}
	}
}
