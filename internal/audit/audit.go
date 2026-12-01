// Package audit emits bounded, structured security events. It deliberately
// accepts no request bodies, URLs, headers, email addresses or raw errors.
package audit

import (
	"io"
	"log/slog"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

type Event string

const (
	LoginSuccess Event = "login_success"
	LoginFailed Event = "login_failed"
	OTPAttempts Event = "otp_attempts_exhausted"
	OTPIssuance Event = "otp_issuance_limit"
	OTPCooldown Event = "otp_resend_cooldown"
	AccountLimit Event = "account_rate_limited"
	RefreshReuse Event = "refresh_token_reuse"
	SessionRevoked Event = "session_revoked"
	PasswordReset Event = "password_reset"
	RateLimit Event = "rate_limit"
	ConnectionLimit Event = "ws_connection_limit"
	LeaseLost Event = "ws_lease_lost"
	OriginRejected Event = "origin_rejected"
	AccessDenied Event = "access_denied"
	UploadRejected Event = "upload_rejected"
	BodyRejected Event = "body_rejected"
	QueueFull Event = "chat_queue_full"
	DeadLetter Event = "chat_dead_letter"
	DependencyUnavailable Event = "security_dependency_unavailable"
	HandlerPanic Event = "handler_panic"
	FinancialIntegrity Event = "financial_integrity_violation"
)

func known(e Event) bool {
	switch e {
	case LoginSuccess,LoginFailed,OTPAttempts,OTPIssuance,OTPCooldown,AccountLimit,RefreshReuse,SessionRevoked,PasswordReset,RateLimit,ConnectionLimit,LeaseLost,OriginRejected,AccessDenied,UploadRejected,BodyRejected,QueueFull,DeadLetter,DependencyUnavailable,HandlerPanic,FinancialIntegrity:
		return true
	}
	return false
}

// Only verified server-side UUIDs and a normalized trusted client IP may
// populate these fields. Scope is a closed vocabulary, not a raw path/command.
type Fields struct {
	UserID, SessionID, IP, OrderID string
	Scope string
	Status int
	Count int
}
func safeScope(s string) string {
	switch s {
	case "payment_missing","payment_reference","payment_method_invalid","state_invalid","status_mismatch","amount_invalid","amount_mismatch","empty_order","item_invalid","subtotal_mismatch","total_mismatch","delivery_missing","shipping_mismatch","snapshot_missing","legacy_snapshot_incomplete":
		return s
	case "http","ws","login","otp","session","refresh","password_reset","session_limit","logout","refresh_reuse","avatar","product","queue","invalid_message","retry_exhausted","api_ip","api_global","ip","user_id","product_owner","orders_sales","order_quote","order_payment","livestream","live_media","reverse_geocode","public_read","ws_connect","session_user","ws_local":
		return s
	}
	return ""
}
func safeID(s string)string{
	u,err:=uuid.Parse(s)
	if err!=nil||u==uuid.Nil||u.String()!=s{return ""}
	return s
}
func safeIP(s string)string{
	ip,err:=netip.ParseAddr(s)
	if err!=nil{return ""}
	return ip.Unmap().WithZone("").String()
}
type window struct{ start time.Time; emitted, suppressed uint64 }

// A fixed number of buckets, one per event, not per IP/account/route. A noisy
// event cannot consume every other event's budget. No unbounded queues/maps.
// Suppression totals are emitted with the next admitted event after rollover.
type Logger struct {
	mu sync.Mutex
	log *slog.Logger
	windows map[Event]window
	limit uint64
	now func()time.Time
}
func New(w io.Writer,limit uint64)*Logger{
	if limit==0{limit=1}
	return &Logger{log:slog.New(slog.NewJSONHandler(w,nil)),windows:make(map[Event]window),limit:limit,now:time.Now}
}
const RecordedContextKey = "middlewares.securityAuditRecorded"

var standard atomic.Pointer[Logger]
func init(){standard.Store(New(os.Stdout,60))}

// SwapLogger replaces the process sink and returns the previous logger.
// Configure before serving traffic; tests restore the old logger afterward.
func SwapLogger(l *Logger)*Logger{
	if l==nil{panic("nil audit logger")}
	return standard.Swap(l)
}
func Record(e Event,f Fields){standard.Load().Record(e,f)}
func (l *Logger) Record(e Event,f Fields){
	if !known(e){return}
	now:=l.now()
	l.mu.Lock()
	w:=l.windows[e]
	var suppressed uint64
	if w.start.IsZero()||now.Sub(w.start)>=time.Minute{
		suppressed=w.suppressed
		w=window{start:now}
	}
	if w.emitted>=l.limit{
		if w.suppressed<^uint64(0){w.suppressed++}
		l.windows[e]=w;l.mu.Unlock();return
	}
	w.emitted++
	l.windows[e]=w
	l.mu.Unlock()
	attrs:=[]any{"kind","security_audit","event",string(e)}
	if id:=safeID(f.UserID);id!=""{attrs=append(attrs,"user_id",id)}
	if id:=safeID(f.OrderID);id!=""{attrs=append(attrs,"order_id",id)}
	if id:=safeID(f.SessionID);id!=""{attrs=append(attrs,"session_id",id)}
	if ip:=safeIP(f.IP);ip!=""{attrs=append(attrs,"ip",ip)}
	if scope:=safeScope(f.Scope);scope!=""{attrs=append(attrs,"scope",scope)}
	if f.Status>=100&&f.Status<=599{attrs=append(attrs,"status",f.Status)}
	if f.Count>0{attrs=append(attrs,"count",f.Count)}
	if suppressed>0{attrs=append(attrs,"suppressed_previous_window",suppressed)}
	l.log.Info("security event",attrs...)
}
