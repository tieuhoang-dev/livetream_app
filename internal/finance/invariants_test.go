package finance

import (
	"testing"
	"time"
	"livesteam_app/models"
)
func fixture() Snapshot{
	sub,fee:=100.02,20000.0
	key:="key"
	return Snapshot{Order:models.Order{ID:"order",RequestKey:&key,Status:"pending",TotalAmount:20100.02,ItemsSubtotal:&sub,ShippingFee:&fee},
		Payment:&models.Payment{OrderID:"order",Amount:20100.02,Status:"pending",PaymentMethod:"cod"},
		Items:[]models.OrderItem{{OrderID:"order",ProductID:"product",PriceAtPurchase:50.01,Quantity:2}},
		Delivery:&models.OrderDelivery{OrderID:"order",Shipping:&models.ShippingQuoteSnapshot{Provider:"ghn",QuotedAt:time.Now(),TotalFee:20000}}}
}
func TestStateMachine(t *testing.T){
	states:=[]State{Pending,Paid,Cancelled,Refunded,"bogus"}
	for _,from:=range states{for _,to:=range states{
		want:=(from==Pending&&(to==Paid||to==Cancelled))||(from==Paid&&to==Refunded)
		if CanTransition(from,to)!=want{t.Fatal(from,to)}
	}}
	for _,method:=range []string{"cod","bank_transfer","manual"," manual "}{if _,ok:=PaymentMethod(method);!ok{t.Fatal(method)}}
	for _,method:=range []string{"","fake","COD","  "}{if _,ok:=PaymentMethod(method);ok{t.Fatal(method)}}
}
func TestFinancialInvariants(t *testing.T){
	if issues:=Check(fixture());len(issues)!=0{t.Fatal(issues)}
	for _,tc:=range []struct{name string; mutate func(*Snapshot); want Issue}{
		{"payment missing",func(s *Snapshot){s.Payment=nil},PaymentMissing},
		{"payment reference",func(s *Snapshot){s.Payment.OrderID="other"},PaymentReference},
		{"method",func(s *Snapshot){s.Payment.PaymentMethod="fake"},InvalidMethod},
		{"invalid state",func(s *Snapshot){s.Order.Status="fake"},StateInvalid},
		{"status mismatch",func(s *Snapshot){s.Payment.Status="paid"},StatusMismatch},
		{"negative amount",func(s *Snapshot){s.Payment.Amount=-1},AmountInvalid},
		{"amount mismatch",func(s *Snapshot){s.Payment.Amount=20100.01},AmountMismatch},
		{"empty items",func(s *Snapshot){s.Items=nil},EmptyOrder},
		{"invalid item",func(s *Snapshot){s.Items[0].Quantity=0},ItemInvalid},
		{"overflow item",func(s *Snapshot){s.Items[0].PriceAtPurchase=99999999.99;s.Items[0].Quantity=1000000},ItemInvalid},
		{"subtotal mismatch",func(s *Snapshot){*s.Order.ItemsSubtotal=100.01},SubtotalMismatch},
		{"total mismatch",func(s *Snapshot){s.Order.TotalAmount=20100.03},TotalMismatch},
		{"delivery missing",func(s *Snapshot){s.Delivery=nil},DeliveryMissing},
		{"shipping mismatch",func(s *Snapshot){s.Delivery.Shipping.TotalFee=20001},ShippingMismatch},
		{"missing snapshot",func(s *Snapshot){s.Order.ShippingFee=nil},SnapshotMissing},
		{"legacy incomplete",func(s *Snapshot){s.Order.RequestKey=nil;s.Order.ShippingFee=nil},LegacySnapshot},
	}{
		t.Run(tc.name,func(t *testing.T){
			s:=fixture();tc.mutate(&s)
			for _,i:=range Check(s){if i==tc.want{return}}
			t.Fatal("missing issue",tc.want,Check(s))
		})
	}
}
