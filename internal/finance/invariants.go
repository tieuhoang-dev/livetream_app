// Package finance defines local financial invariants for mutations and
// read-only reconciliation, independently of database access.
package finance

import (
	"strings"
	"livesteam_app/internal/money"
	"livesteam_app/models"
)

type State string
const (
	Pending State = "pending"
	Paid State = "paid"
	Cancelled State = "cancelled"
	Refunded State = "refunded"
)
func ValidState(s State)bool{
	switch s{case Pending,Paid,Cancelled,Refunded:return true}
	return false
}
func CanTransition(from,to State)bool{
	return (from==Pending&&(to==Paid||to==Cancelled))||(from==Paid&&to==Refunded)
}
func PaymentMethod(raw string)(string,bool){
	method:=strings.TrimSpace(raw)
	switch method{case "manual","cod","bank_transfer":return method,true}
	return "",false
}
type Issue string
const (
	PaymentMissing Issue = "payment_missing"
	PaymentReference Issue = "payment_reference"
	InvalidMethod Issue = "payment_method_invalid"
	StateInvalid Issue = "state_invalid"
	StatusMismatch Issue = "status_mismatch"
	AmountInvalid Issue = "amount_invalid"
	AmountMismatch Issue = "amount_mismatch"
	EmptyOrder Issue = "empty_order"
	ItemInvalid Issue = "item_invalid"
	SubtotalMismatch Issue = "subtotal_mismatch"
	TotalMismatch Issue = "total_mismatch"
	DeliveryMissing Issue = "delivery_missing"
	ShippingMismatch Issue = "shipping_mismatch"
	SnapshotMissing Issue = "snapshot_missing"
	LegacySnapshot Issue = "legacy_snapshot_incomplete"
)
type Snapshot struct{
	Order models.Order
	Payment *models.Payment
	Items []models.OrderItem
	Delivery *models.OrderDelivery
}
// Check reports a bounded deterministic set of issue codes. Never infer
// historical amounts from current catalog prices or carrier quotes.
func Check(s Snapshot) []Issue {
	var issues []Issue
	add:=func(i Issue){
		for _,old:=range issues{if old==i{return}}
		issues=append(issues,i)
	}
	missing:=func(i Issue){
		if s.Order.RequestKey==nil{add(LegacySnapshot)}else{add(i)}
	}
	o:=s.Order
	total,totalErr:=money.FromFloat(o.TotalAmount,money.MaxOrder)
	if totalErr!=nil{add(AmountInvalid)}
	if !ValidState(State(o.Status)){add(StateInvalid)}
	if s.Payment==nil{add(PaymentMissing)}else{
		p:=s.Payment
		if p.OrderID!=o.ID{add(PaymentReference)}
		if method,ok:=PaymentMethod(p.PaymentMethod);!ok||method!=p.PaymentMethod{add(InvalidMethod)}
		if !ValidState(State(p.Status)){add(StateInvalid)}
		if p.Status!=o.Status{add(StatusMismatch)}
		amount,err:=money.FromFloat(p.Amount,money.MaxOrder)
		if err!=nil{add(AmountInvalid)}else if totalErr==nil&&amount!=total{add(AmountMismatch)}
	}
	var itemsTotal int64
	itemsValid:=len(s.Items)>0
	if !itemsValid{add(EmptyOrder)}
	for _,item:=range s.Items{
		unit,err:=money.FromFloat(item.PriceAtPurchase,money.MaxUnit)
		if err!=nil||item.OrderID!=o.ID||item.Quantity<=0||item.Quantity>1000000||item.ProductID==""{
			add(ItemInvalid);itemsValid=false;continue
		}
		line,err:=money.Multiply(unit,int64(item.Quantity),money.MaxOrder)
		if err!=nil{add(ItemInvalid);itemsValid=false;continue}
		next,err:=money.Add(itemsTotal,line,money.MaxOrder)
		if err!=nil{add(ItemInvalid);itemsValid=false;continue}
		itemsTotal=next
	}
	var subtotal,shipping int64
	subOK,shipOK:=false,false
	if o.ItemsSubtotal==nil{missing(SnapshotMissing)}else{
		var err error
		subtotal,err=money.FromFloat(*o.ItemsSubtotal,money.MaxOrder)
		subOK=err==nil
		if !subOK{add(AmountInvalid)}else if itemsValid&&subtotal!=itemsTotal{add(SubtotalMismatch)}
	}
	if o.ShippingFee==nil{missing(SnapshotMissing)}else{
		var err error
		shipping,err=money.FromFloat(*o.ShippingFee,money.MaxOrder)
		shipOK=err==nil
		if !shipOK{add(AmountInvalid)}
	}
	if subOK&&shipOK{
		sum,err:=money.Add(subtotal,shipping,money.MaxOrder)
		if err!=nil||(totalErr==nil&&sum!=total){add(TotalMismatch)}
	}
	if s.Delivery==nil{missing(DeliveryMissing)}else if s.Delivery.OrderID!=o.ID{add(ShippingMismatch)}else if q:=s.Delivery.Shipping;q==nil||q.Provider==""||q.QuotedAt.IsZero(){
		missing(SnapshotMissing)
	}else{
		fee,err:=money.FromWholeVND(q.TotalFee)
		_,serviceErr:=money.FromWholeVND(q.ServiceFee)
		_,insuranceErr:=money.FromWholeVND(q.InsuranceFee)
		if err!=nil||serviceErr!=nil||insuranceErr!=nil||(shipOK&&fee!=shipping){add(ShippingMismatch)}
	}
	return issues
}
type Violation struct{ Issues []Issue }
func (v *Violation) Error()string{
	for _,i:=range v.Issues{if i==PaymentMissing{return "payment_not_found"}}
	return "financial_integrity_violation"
}
