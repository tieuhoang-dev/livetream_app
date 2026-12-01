package services

import (
	"context"
	"errors"
	"livesteam_app/internal/audit"
	"livesteam_app/internal/finance"
	"livesteam_app/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Caller already holds authorized live/order locks. Use the same validated
// child rows for subsequent mutations.
func lockFinancialSnapshot(tx *gorm.DB,order *models.Order)(finance.Snapshot,error){
	s:=finance.Snapshot{Order:*order}
	var payment models.Payment
	err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).Take(&payment,"order_id = ?",order.ID).Error
	if err==nil{s.Payment=&payment}else if !errors.Is(err,gorm.ErrRecordNotFound){return s,err}
	if err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).Where("order_id = ?",order.ID).Order("product_id ASC, id ASC").Find(&s.Items).Error;err!=nil{return s,err}
	var delivery models.OrderDelivery
	err=tx.Clauses(clause.Locking{Strength:"UPDATE"}).Take(&delivery,"order_id = ?",order.ID).Error
	if err==nil{s.Delivery=&delivery}else if !errors.Is(err,gorm.ErrRecordNotFound){return s,err}
	if issues:=finance.Check(s);len(issues)>0{return s,&finance.Violation{Issues:issues}}
	return s,nil
}
// Audit once after final transaction result, not inside a retry callback.
func financialMutation(ctx context.Context,actor,id string,fn func(*gorm.DB)error)error{
	err:=transactOrder(ctx,id,fn)
	var v *finance.Violation
	if errors.As(err,&v)&&len(v.Issues)>0{
		status:=409
		if err.Error()=="payment_not_found"{status=404}
		audit.Record(audit.FinancialIntegrity,audit.Fields{UserID:actor,OrderID:id,Scope:string(v.Issues[0]),Status:status,Count:len(v.Issues)})
	}
	return err
}
