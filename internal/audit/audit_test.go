package audit

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAuditBoundedAndSanitized(t *testing.T){
	var b bytes.Buffer
	l:=New(&b,2)
	now:=time.Now()
	l.now=func()time.Time{return now}
	user,sid:=uuid.NewString(),uuid.NewString()
	fields:=Fields{UserID:user,SessionID:sid,IP:"::ffff:192.0.2.1",Scope:"login",Status:200}
	var wg sync.WaitGroup
	for i:=0;i<40;i++{wg.Add(1);go func(){defer wg.Done();l.Record(LoginSuccess,fields)}()}
	wg.Wait()
	l.Record(RefreshReuse,Fields{UserID:"secret-token-marker",IP:"secret-ip-marker",Scope:"secret-scope-marker",SessionID:"secret-session-marker"})
	l.Record(Event("secret-event-marker"),fields)
	now=now.Add(time.Minute)
	l.Record(LoginSuccess,fields)
	if strings.Contains(b.String(),"secret-"){t.Fatal("untrusted field leaked")}
	lines:=strings.Split(strings.TrimSpace(b.String()),"\n")
	if len(lines)!=4{t.Fatalf("expected four records, got %d",len(lines))}
	for i,line:=range lines{
		var row map[string]any
		if err:=json.Unmarshal([]byte(line),&row);err!=nil{t.Fatal(err)}
		if row["kind"]!="security_audit"{t.Fatal("missing audit kind")}
		if i==2{
			for _,k:=range []string{"user_id","session_id","ip","scope"}{if _,ok:=row[k];ok{t.Fatal("invalid field retained",k)}}
			if row["event"]!=string(RefreshReuse){t.Fatal("event starvation")}
		}else if row["user_id"]!=user||row["session_id"]!=sid||row["ip"]!="192.0.2.1"{t.Fatal("missing normalized identity")}
		if i==3&&row["suppressed_previous_window"]!=float64(38){t.Fatal("wrong suppressed count",row)}
	}
	if len(l.windows)!=2{t.Fatal("unbounded event cardinality")}
}

func TestFinancialAuditFields(t *testing.T){
	var b bytes.Buffer
	l:=New(&b,5)
	actor,order:=uuid.NewString(),uuid.NewString()
	l.Record(FinancialIntegrity,Fields{UserID:actor,OrderID:order,Scope:"amount_mismatch",Status:409,Count:2})
	l.Record(FinancialIntegrity,Fields{OrderID:"secret-marker",Scope:"secret-reason"})
	if strings.Contains(b.String(),"secret-"){t.Fatal("untrusted financial audit field leaked")}
	lines:=strings.Split(strings.TrimSpace(b.String()),"\n")
	if len(lines)!=2{t.Fatal("expected two events",len(lines))}
	var row map[string]any
	if err:=json.Unmarshal([]byte(lines[0]),&row);err!=nil{t.Fatal(err)}
	if row["event"]!=string(FinancialIntegrity)||row["order_id"]!=order||row["user_id"]!=actor||row["scope"]!="amount_mismatch"||row["count"]!=float64(2)||row["status"]!=float64(409){t.Fatal("financial audit fields missing",row)}
}
