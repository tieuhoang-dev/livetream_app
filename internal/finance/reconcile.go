package finance

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"livesteam_app/models"
)

const (
	DefaultBatchSize = 100
	MaxBatchSize = 500
	maxBatchChildren = 10000
	PaymentDuplicate Issue = "payment_duplicate"
	PaymentOrphan Issue = "payment_orphan"
	ItemOrphan Issue = "item_orphan"
	DeliveryOrphan Issue = "delivery_orphan"
)

type Finding struct {
	Type string `json:"type"`
	OrderID string `json:"order_id"`
	Entity string `json:"entity"`
	RecordID string `json:"record_id,omitempty"`
	Issues []Issue `json:"issues"`
}
type Report struct {
	Type string `json:"type"`
	Complete bool `json:"complete"`
	OrdersScanned int64 `json:"orders_scanned"`
	OrdersValid int64 `json:"orders_valid"`
	OrdersInconsistent int64 `json:"orders_inconsistent"`
	OrdersLegacyIncomplete int64 `json:"orders_legacy_incomplete"`
	OrphanRecords int64 `json:"orphan_records"`
	IssueCounts map[Issue]int64 `json:"issue_counts"`
}
func (r Report) HasFindings()bool{
	return r.OrdersInconsistent>0||r.OrdersLegacyIncomplete>0||r.OrphanRecords>0
}

// Do not output arbitrary legacy identifiers as raw text. Canonical UUIDs
// are useful for repair; a digest lets operators correlate malformed IDs.
func reportID(id string)string{
	if u,err:=uuid.Parse(id);err==nil&&u!=uuid.Nil&&u.String()==id{return id}
	return fmt.Sprintf("sha256:%x",sha256.Sum256([]byte(id)))
}
type ScanError struct{ Stage string; Err error }
func (e *ScanError) Error()string{return e.Stage+": "+e.Err.Error()}
func (e *ScanError) Unwrap()error{return e.Err}
func scanErr(stage string,err error)error{return &ScanError{Stage:stage,Err:err}}

// Reconcile reads one consistent MVCC snapshot with no locking reads or
// writes. It streams findings, then emits a complete summary only once
// the read-only transaction has successfully ended. The caller must discard
// partial output as a complete report if any error occurs.
func Reconcile(ctx context.Context,db *gorm.DB,batch int,out io.Writer)(Report,error){
	r:=Report{Type:"summary",IssueCounts:make(map[Issue]int64)}
	if db==nil||out==nil||batch<1||batch>MaxBatchSize{return r,scanErr("options",errors.New("invalid reconciliation options"))}
	enc:=json.NewEncoder(out)
	emit:=func(f Finding)error{
		f.Type="finding"
		f.OrderID=reportID(f.OrderID)
		if f.RecordID!=""{f.RecordID=reportID(f.RecordID)}
		if err:=enc.Encode(f);err!=nil{return scanErr("report_write",err)}
		for _,issue:=range f.Issues{r.IssueCounts[issue]++}
		return nil
	}
	err:=db.WithContext(ctx).Transaction(func(tx *gorm.DB)error{
		if err:=scanOrders(tx,batch,&r,emit);err!=nil{return err}
		return scanOrphans(tx,batch,&r,emit)
	},&sql.TxOptions{Isolation:sql.LevelRepeatableRead,ReadOnly:true})
	if err!=nil{
		var se *ScanError
		if errors.As(err,&se){return r,err}
		return r,scanErr("snapshot_transaction",err)
	}
	if err:=ctx.Err();err!=nil{return r,scanErr("snapshot_transaction",err)}
	r.Complete=true
	if err:=enc.Encode(r);err!=nil{r.Complete=false;return r,scanErr("report_write",err)}
	return r,nil
}

func scanOrders(tx *gorm.DB,batch int,r *Report,emit func(Finding)error)error{
	var cursor string
	started:=false
	for{
		if err:=tx.Statement.Context.Err();err!=nil{return scanErr("orders",err)}
		var orders []models.Order
		query:=tx.Model(&models.Order{}).Select("id","status","total_amount","items_subtotal","shipping_fee","request_key")
		if started{query=query.Where("id > ?",cursor)}
		if err:=query.Order("id ASC").Limit(batch).Find(&orders).Error;err!=nil{return scanErr("orders",err)}
		if len(orders)==0{return nil}
		ids:=make([]string,len(orders))
		for i,o:=range orders{ids[i]=o.ID}
		var payments []models.Payment
		var items []models.OrderItem
		var deliveries []models.OrderDelivery
		if err:=tx.Select("id","order_id","status","amount","payment_method").Where("order_id IN ?",ids).Order("order_id ASC, id ASC").Limit(maxBatchChildren+1).Find(&payments).Error;err!=nil{return scanErr("payments",err)}
		if err:=tx.Select("id","order_id","product_id","quantity","price_at_purchase").Where("order_id IN ?",ids).Order("order_id ASC, id ASC").Limit(maxBatchChildren+1).Find(&items).Error;err!=nil{return scanErr("items",err)}
		// Read only financial snapshot fields, not addresses/phones/notes.
		if err:=tx.Select("order_id","shipping_provider","shipping_quoted_at","shipping_total_fee","shipping_service_fee","shipping_insurance_fee").Where("order_id IN ?",ids).Order("order_id ASC").Limit(maxBatchChildren+1).Find(&deliveries).Error;err!=nil{return scanErr("deliveries",err)}
		if len(payments)>maxBatchChildren||len(items)>maxBatchChildren||len(deliveries)>maxBatchChildren{
			return scanErr("batch_child_limit",errors.New("reduce batch size; oversized single order requires manual review"))
		}
		pByOrder:=make(map[string][]*models.Payment,len(orders))
		iByOrder:=make(map[string][]models.OrderItem,len(orders))
		dByOrder:=make(map[string]*models.OrderDelivery,len(orders))
		for i:=range payments{p:=&payments[i];pByOrder[p.OrderID]=append(pByOrder[p.OrderID],p)}
		for _,item:=range items{iByOrder[item.OrderID]=append(iByOrder[item.OrderID],item)}
		for i:=range deliveries{d:=&deliveries[i];dByOrder[d.OrderID]=d}
		for _,o:=range orders{
			if err:=tx.Statement.Context.Err();err!=nil{return scanErr("orders",err)}
			p:=pByOrder[o.ID]
			s:=Snapshot{Order:o,Items:iByOrder[o.ID],Delivery:dByOrder[o.ID]}
			if len(p)>0{s.Payment=p[0]}
			issues:=Check(s)
			if len(p)>1{issues=append(issues,PaymentDuplicate)}
			r.OrdersScanned++
			switch{
			case len(issues)==0:r.OrdersValid++
			case len(issues)==1&&issues[0]==LegacySnapshot:r.OrdersLegacyIncomplete++
			default:r.OrdersInconsistent++
			}
			if len(issues)>0{
				if err:=emit(Finding{OrderID:o.ID,Entity:"order",Issues:issues});err!=nil{return err}
			}
		}
		cursor=orders[len(orders)-1].ID
		started=true
		if len(orders)<batch{return nil}
	}
}

func physicalTable(tx *gorm.DB,model any)(string,error){
	stmt:=&gorm.Statement{DB:tx}
	if err:=stmt.Parse(model);err!=nil{return "",err}
	return stmt.Table,nil
}
func scanOrphans(tx *gorm.DB,batch int,r *Report,emit func(Finding)error)error{
	parent,err:=physicalTable(tx,&models.Order{})
	if err!=nil{return scanErr("orphan_schema",err)}
	for _,kind:=range []struct{model any; entity,key string; issue Issue}{
		{&models.Payment{},"payment","id",PaymentOrphan},
		{&models.OrderItem{},"order_item","id",ItemOrphan},
		{&models.OrderDelivery{},"delivery","order_id",DeliveryOrphan},
	}{
		table,err:=physicalTable(tx,kind.model)
		if err!=nil{return scanErr("orphan_schema",err)}
		cursor,started:="",false
		for{
			if err:=tx.Statement.Context.Err();err!=nil{return scanErr("orphans",err)}
			var rows []struct{RecordID,OrderID string}
			// Identifiers are internal model table names and constant keys,
			// never caller input. NOT EXISTS also catches NULL parent keys.
			sub:=tx.Table(parent+" AS parent").Select("1").Where("parent.id = child.order_id")
			q:=tx.Table(table+" AS child").Select("child."+kind.key+" AS record_id, child.order_id AS order_id").Where("NOT EXISTS (?)",sub)
			if started{q=q.Where("child."+kind.key+" > ?",cursor)}
			if err:=q.Order("child."+kind.key+" ASC").Limit(batch).Scan(&rows).Error;err!=nil{return scanErr("orphans",err)}
			if len(rows)==0{break}
			for _,row:=range rows{
				if err:=emit(Finding{OrderID:row.OrderID,Entity:kind.entity,RecordID:row.RecordID,Issues:[]Issue{kind.issue}});err!=nil{return err}
				r.OrphanRecords++
			}
			cursor,started=rows[len(rows)-1].RecordID,true
			if len(rows)<batch{break}
		}
	}
	return nil
}
