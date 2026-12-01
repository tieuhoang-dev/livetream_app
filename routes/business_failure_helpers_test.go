package routes_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"livesteam_app/models"
)

// Preserve result order and wait for all writers, even when a request fails.
func parallelBusinessCalls(n int, fn func(int)int) []int {
	codes:=make([]int,n)
	start:=make(chan struct{})
	var wg sync.WaitGroup
	for i:=0;i<n;i++{
		wg.Add(1)
		go func(i int){defer wg.Done();<-start;codes[i]=fn(i)}(i)
	}
	close(start);wg.Wait()
	return codes
}
func businessHTTPCode(client *http.Client, base, token, path, body string)int{
	req,err:=http.NewRequest("POST",base+path,strings.NewReader(body))
	if err!=nil{return 0}
	req.Header.Set("Authorization","Bearer "+token)
	req.Header.Set("Content-Type","application/json")
	res,err:=client.Do(req)
	if err!=nil{return 0}
	defer res.Body.Close()
	io.Copy(io.Discard,res.Body)
	return res.StatusCode
}
func assertBusinessOrderState(t *testing.T,db *gorm.DB,id,status string){
	t.Helper()
	var order models.Order
	if err:=db.Take(&order,"id = ?",id).Error;err!=nil||order.Status!=status{t.Fatal("wrong order status",order.Status,err)}
	var payments []models.Payment
	if err:=db.Where("order_id = ?",id).Find(&payments).Error;err!=nil||len(payments)!=1||payments[0].Status!=status||payments[0].Amount!=order.TotalAmount{t.Fatal("payment/order mismatch",payments,err)}
}
func assertBusinessLiveClosed(t *testing.T,db *gorm.DB,liveID,productID string){
	t.Helper()
	var live models.Livestream
	if err:=db.Take(&live,"id = ?",liveID).Error;err!=nil||live.Status!="end"||live.EndedAt==nil{t.Fatal("live did not end",err)}
	var allocation models.LivestreamProduct
	if err:=db.Take(&allocation,"livestream_id = ? AND product_id = ?",liveID,productID).Error;err!=nil||allocation.Status!="closed"||allocation.StockQuantity!=0{t.Fatal("closed allocation not drained",err)}
}

// Test-only GORM hooks, registered on the disposable integration DB while
// no other test mutations are active. After SQL success, return a domain-neutral
// failure before commit; the production transaction helper performs rollback.
// No production failpoint or HTTP switch is added.
func injectBusinessFailure(t *testing.T,db *gorm.DB,table string,update bool,observe func(*gorm.DB),run func())int{
	t.Helper()
	name:="test:business-failure:"+uuid.NewString()
	var hits atomic.Int32
	fail:=func(tx *gorm.DB){
		if tx.Error==nil&&tx.Statement.Table==table&&tx.RowsAffected>0{
			hits.Add(1)
			tx.AddError(errors.New("injected post-write failure"))
		}
	}
	create:=db.Callback().Create()
	if err:=create.After("gorm:create").Before("gorm:commit_or_rollback_transaction").Register(name,func(tx *gorm.DB){
		if observe!=nil&&tx.Error==nil{observe(tx)}
		if !update{fail(tx)}
	});err!=nil{t.Fatal(err)}
	defer func(){if err:=create.Remove(name);err!=nil{t.Error(err)}}()
	if update{
		updates:=db.Callback().Update()
		if err:=updates.After("gorm:update").Before("gorm:commit_or_rollback_transaction").Register(name,fail);err!=nil{t.Fatal(err)}
		defer func(){if err:=updates.Remove(name);err!=nil{t.Error(err)}}()
	}
	run()
	return int(hits.Load())
}
func assertNoBusinessOrderEvent(t *testing.T,ws *wsTestClient,sub string){
	t.Helper()
	for _,event:=range ws.inbox{
		if event["subscription_id"]==sub&&event["event"]=="order.changed"{t.Fatal("unexpected order event",event)}
	}
}
