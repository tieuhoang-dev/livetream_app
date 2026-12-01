package finance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
	"livesteam_app/models"
)

func reconciliationDB(t *testing.T)*gorm.DB{
	t.Helper()
	dsn:=os.Getenv("TEST_MYSQL_DSN")
	if dsn==""{t.Skip("set TEST_MYSQL_DSN to a disposable database")}
	prefix:="rc_"+strings.ReplaceAll(uuid.NewString(),"-","")[:10]+"_"
	db,err:=gorm.Open(mysql.Open(dsn),&gorm.Config{
		DisableForeignKeyConstraintWhenMigrating:true,
		NamingStrategy:schema.NamingStrategy{TablePrefix:prefix},
		Logger:logger.Default.LogMode(logger.Silent),
	})
	if err!=nil{t.Fatal(err)}
	pool,err:=db.DB()
	if err!=nil{t.Fatal(err)}
	pool.SetMaxOpenConns(4)
	t.Cleanup(func(){
		tables,err:=db.Migrator().GetTables()
		if err!=nil{t.Error(err)}
		for _,table:=range tables{if strings.HasPrefix(table,prefix){
			if err:=db.Migrator().DropTable(table);err!=nil{t.Error(err)}
		}}
		pool.Close()
	})
	if err:=models.MigrateAll(db);err!=nil{t.Fatal(err)}
	return db
}
func saveReconciliationFixture(t *testing.T,db *gorm.DB,id string,change func(*Snapshot))Snapshot{
	t.Helper()
	s:=fixture()
	s.Order.ID=id
	s.Order.UserID=uuid.NewString()
	key:=uuid.NewString();s.Order.RequestKey=&key
	s.Payment.ID=uuid.NewString();s.Payment.OrderID=id
	s.Items[0].ID=uuid.NewString();s.Items[0].OrderID=id;s.Items[0].ProductID=uuid.NewString()
	s.Delivery.OrderID=id
	s.Delivery.Recipient.Name="private-recipient-marker"
	s.Delivery.Recipient.Phone="private-phone-marker"
	s.Delivery.Note="private-note-marker"
	if change!=nil{change(&s)}
	if err:=db.Create(&s.Order).Error;err!=nil{t.Fatal(err)}
	if s.Payment!=nil{if err:=db.Create(s.Payment).Error;err!=nil{t.Fatal(err)}}
	if len(s.Items)>0{if err:=db.Create(&s.Items).Error;err!=nil{t.Fatal(err)}}
	if s.Delivery!=nil{if err:=db.Create(s.Delivery).Error;err!=nil{t.Fatal(err)}}
	return s
}
func reconciliationReport(t *testing.T,b *bytes.Buffer)([]Finding,Report){
	t.Helper()
	dec:=json.NewDecoder(bytes.NewReader(b.Bytes()))
	var findings []Finding
	for{
		var raw json.RawMessage
		if err:=dec.Decode(&raw);err!=nil{t.Fatal("missing final summary",err)}
		var head struct{Type string}
		if err:=json.Unmarshal(raw,&head);err!=nil{t.Fatal(err)}
		switch head.Type{
		case "finding":
			var f Finding
			if err:=json.Unmarshal(raw,&f);err!=nil{t.Fatal(err)}
			findings=append(findings,f)
		case "summary":
			var r Report
			if err:=json.Unmarshal(raw,&r);err!=nil||!r.Complete{t.Fatal("invalid final summary",err,r)}
			if err:=dec.Decode(&raw);err!=io.EOF{t.Fatal("unexpected records after summary",err)}
			return findings,r
		default:t.Fatal("unknown report type",head.Type)
		}
	}
}
func TestReconciliationMySQL(t *testing.T){
	db:=reconciliationDB(t)
	ctx,cancel:=context.WithTimeout(context.Background(),25*time.Second);defer cancel()
	valid:=saveReconciliationFixture(t,db,uuid.NewString(),nil)
	zero:=saveReconciliationFixture(t,db,uuid.NewString(),func(s *Snapshot){
		s.Order.TotalAmount=0;*s.Order.ItemsSubtotal=0;*s.Order.ShippingFee=0
		s.Payment.Amount=0;s.Items[0].PriceAtPurchase=0;s.Delivery.Shipping.TotalFee=0
		s.Order.Status="refunded";s.Payment.Status="refunded"
	})
	bad:=saveReconciliationFixture(t,db,uuid.NewString(),func(s *Snapshot){s.Payment.Amount=10;s.Payment.Status="paid"})
	legacy:=saveReconciliationFixture(t,db,uuid.NewString(),func(s *Snapshot){s.Order.RequestKey=nil;s.Order.ShippingFee=nil;s.Delivery=nil})
	missing:=saveReconciliationFixture(t,db,uuid.NewString(),func(s *Snapshot){s.Payment=nil;s.Items=nil;s.Delivery=nil})
	mixed:=saveReconciliationFixture(t,db,uuid.NewString(),func(s *Snapshot){s.Order.RequestKey=nil;s.Order.ShippingFee=nil;s.Payment.Amount=1})
	duplicate:=saveReconciliationFixture(t,db,uuid.NewString(),nil)
	// Simulate a pre-4B database without the unique payment index.
	if err:=db.Migrator().DropIndex(&models.Payment{},"uq_payment_order");err!=nil{t.Fatal(err)}
	p:=*duplicate.Payment;p.ID=uuid.NewString()
	if err:=db.Create(&p).Error;err!=nil{t.Fatal(err)}
	// Three different orphan types, plus a second payment to force pagination.
	orphanID:=uuid.NewString()
	for i:=0;i<2;i++{p.ID=uuid.NewString();p.OrderID=orphanID;if err:=db.Create(&p).Error;err!=nil{t.Fatal(err)}}
	item:=valid.Items[0];item.ID=uuid.NewString();item.OrderID=orphanID
	if err:=db.Create(&item).Error;err!=nil{t.Fatal(err)}
	d:=*valid.Delivery;d.OrderID=orphanID
	if err:=db.Create(&d).Error;err!=nil{t.Fatal(err)}
	// Capture contents before and after, not only the number of records.
	snapshot:=func()[]any{
		t.Helper()
		var orders []models.Order;var payments []models.Payment;var items []models.OrderItem;var deliveries []models.OrderDelivery
		for _,q:=range []struct{key string;dest any}{{"id",&orders},{"id",&payments},{"id",&items},{"order_id",&deliveries}}{
			if err:=db.Order(q.key).Find(q.dest).Error;err!=nil{t.Fatal(err)}
		}
		return []any{orders,payments,items,deliveries}
	}
	before:=snapshot()
	var out bytes.Buffer
	r,err:=Reconcile(ctx,db,1,&out)
	if err!=nil{t.Fatal(err)}
	if !r.Complete||!r.HasFindings()||r.OrdersScanned!=7||r.OrdersValid!=2||r.OrdersInconsistent!=4||r.OrdersLegacyIncomplete!=1||r.OrphanRecords!=4{t.Fatal("unexpected report",r)}
	if strings.Contains(out.String(),"private-")||strings.Contains(out.String(),valid.Order.UserID)||strings.Contains(out.String(),*valid.Order.RequestKey){t.Fatal("private data in report")}
	findings,summary:=reconciliationReport(t,&out)
	if !reflect.DeepEqual(r,summary)||len(findings)!=9{t.Fatal("wrong streamed report",r,summary,len(findings))}
	expected:=map[string][]Issue{
		bad.Order.ID:{StatusMismatch,AmountMismatch},
		legacy.Order.ID:{LegacySnapshot},
		missing.Order.ID:{PaymentMissing,EmptyOrder,DeliveryMissing},
		mixed.Order.ID:{AmountMismatch,LegacySnapshot},
		duplicate.Order.ID:{PaymentDuplicate},
	}
	orphanCounts:=map[Issue]int{}
	for _,f:=range findings{
		if f.Entity=="order"{
			if !reflect.DeepEqual(f.Issues,expected[f.OrderID]){t.Fatal("unexpected order findings",f)}
			delete(expected,f.OrderID)
		}else{
			if f.OrderID!=orphanID||f.RecordID==""||len(f.Issues)!=1{t.Fatal("wrong orphan",f)}
			orphanCounts[f.Issues[0]]++
		}
		if f.OrderID==valid.Order.ID||f.OrderID==zero.Order.ID{t.Fatal("valid order incorrectly flagged")}
	}
	if len(expected)!=0||orphanCounts[PaymentOrphan]!=2||orphanCounts[ItemOrphan]!=1||orphanCounts[DeliveryOrphan]!=1{t.Fatal("missing findings",expected,orphanCounts)}
	if r.IssueCounts[AmountMismatch]!=2||r.IssueCounts[LegacySnapshot]!=2||r.IssueCounts[PaymentDuplicate]!=1{t.Fatal("wrong issue counts",r.IssueCounts)}
	if !reflect.DeepEqual(before,snapshot()){t.Fatal("reconciliation changed database contents")}
	// The same report must be obtained for larger batches.
	var again bytes.Buffer
	r2,err:=Reconcile(ctx,db,4,&again)
	if err!=nil||!reflect.DeepEqual(r,r2)||out.String()!=again.String(){t.Fatal("batch size changed report",err,r2)}
}
type callbackWriter struct{bytes.Buffer; once func()}
func(w *callbackWriter)Write(p []byte)(int,error){
	if w.once!=nil{fn:=w.once;w.once=nil;fn()}
	return w.Buffer.Write(p)
}
func TestReconciliationSnapshotAndReadOnlyMySQL(t *testing.T){
	db:=reconciliationDB(t)
	ids:=[]string{uuid.NewString(),uuid.NewString()};sort.Strings(ids)
	saveReconciliationFixture(t,db,ids[0],func(s *Snapshot){s.Payment.Amount=1})
	second:=saveReconciliationFixture(t,db,ids[1],nil)
	ctx,cancel:=context.WithTimeout(context.Background(),20*time.Second);defer cancel()
	table,err:=physicalTable(db,&models.Order{})
	if err!=nil{t.Fatal(err)}
	var writeErr error
	attempted:=false
	name:="test:reconcile-readonly"
	if err:=db.Callback().Query().Before("gorm:query").Register(name,func(tx *gorm.DB){
		if attempted{return}
		attempted=true
		writeErr=tx.Session(&gorm.Session{NewDB:true}).Exec("UPDATE ? SET total_amount=total_amount WHERE id=?",clause.Table{Name:table},ids[0]).Error
	});err!=nil{t.Fatal(err)}
	defer db.Callback().Query().Remove(name)
	w:=&callbackWriter{once:func(){
		// A concurrent committed update after the first batch must not
		// change what later batches see in the same read-only snapshot.
		if err:=db.WithContext(ctx).Model(second.Payment).UpdateColumn("amount",1).Error;err!=nil{t.Fatal(err)}
	}}
	r,err:=Reconcile(ctx,db,1,w)
	if err!=nil{t.Fatal(err)}
	var mysqlErr *driver.MySQLError
	if !attempted||!errors.As(writeErr,&mysqlErr)||mysqlErr.Number!=1792{t.Fatal("transaction did not reject writes",writeErr)}
	if r.OrdersInconsistent!=1||r.OrdersValid!=1||r.OrdersScanned!=2{t.Fatal("scan observed inconsistent snapshot",r)}
	var out bytes.Buffer
	r,err=Reconcile(ctx,db,1,&out)
	if err!=nil||r.OrdersInconsistent!=2||r.OrdersValid!=0{t.Fatal("new snapshot missed committed update",r,err)}
}
type brokenReportWriter struct{}
func(brokenReportWriter)Write([]byte)(int,error){return 0,io.ErrClosedPipe}
func TestReconciliationIncompleteReportMySQL(t *testing.T){
	db:=reconciliationDB(t)
	ctx,cancel:=context.WithTimeout(context.Background(),15*time.Second);defer cancel()
	saveReconciliationFixture(t,db,uuid.NewString(),func(s *Snapshot){s.Payment.Amount=1})
	r,err:=Reconcile(ctx,db,1,brokenReportWriter{})
	if err==nil||r.Complete||!errors.Is(err,io.ErrClosedPipe){t.Fatal("write failure reported complete",r,err)}
	stopped,stop:=context.WithCancel(ctx);stop()
	var out bytes.Buffer
	r,err=Reconcile(stopped,db,1,&out)
	if err==nil||r.Complete||out.Len()!=0{t.Fatal("cancelled scan reported complete",r,err)}
}
func TestReconciliationReportID(t *testing.T){
	id:=uuid.NewString()
	if reportID(id)!=id{t.Fatal("valid ID lost")}
	if got:=reportID("private-marker");!strings.HasPrefix(got,"sha256:")||strings.Contains(got,"private")||got!=reportID("private-marker"){t.Fatal("unsafe legacy ID",got)}
	if r,err:=Reconcile(context.Background(),nil,0,io.Discard);err==nil||r.Complete{t.Fatal("invalid options accepted")}
}
