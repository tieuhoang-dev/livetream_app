package services

import (
 "context"
 "errors"
 "net/http"
 "net/http/httptest"
 "sync"
 "testing"
 "time"

 driver "github.com/go-sql-driver/mysql"
 "github.com/google/uuid"
 "go.mongodb.org/mongo-driver/bson"
 "gorm.io/gorm"
 "gorm.io/gorm/clause"
 "livesteam_app/models"
)

func TestStaleLiveInspectionClaimMySQL(t *testing.T){
 db,_,live:=mongoCommentFixture(t)
 ctx,cancel:=context.WithTimeout(context.Background(),12*time.Second);defer cancel()
 now:=time.Now().UTC().Truncate(time.Second)
 if err:=db.Model(&live).Update("signal_expires_at",now.Add(-time.Minute)).Error;err!=nil{t.Fatal(err)}
 entered,release:=make(chan struct{}),make(chan struct{})
 var once sync.Once
 unblock:=func(){once.Do(func(){close(release)})}
 srv:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  close(entered)
  <-release
  w.Write([]byte(`{"participants":[]}`))
 }))
 defer srv.Close();defer unblock()
 t.Setenv("APP_ENV","test");t.Setenv("LIVEKIT_URL","ws://fixture.invalid");t.Setenv("LIVEKIT_API_URL",srv.URL)
 t.Setenv("LIVEKIT_API_KEY","fixture");t.Setenv("LIVEKIT_API_SECRET","fixture-secret")
 done:=make(chan error,1)
 go func(){done<-checkClaimedLive(ctx,live.ID,now,false)}()
 select{case <-entered:case <-ctx.Done():t.Fatal("worker did not reach media API")}
 newer:=uuid.NewString()
 // This UPDATE must be able to commit while media API is blocked.
 // Simulate a lease takeover without a real 30-second sleep.
 newerDeadline:=now.Add(time.Minute)
 update,stop:=context.WithTimeout(ctx,2*time.Second)
 err:=db.WithContext(update).Model(&live).Updates(map[string]any{"media_check_token":newer,"media_check_lease_until":gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 30 SECOND"),"signal_expires_at":newerDeadline}).Error
 stop();if err!=nil{t.Fatal("inspection held SQL lock across media call",err)}
 unblock()
 select{case err:=<-done:if err!=nil{t.Fatal(err)};case <-ctx.Done():t.Fatal("old worker hung")}
 var row models.Livestream
 if err:=db.Take(&row,"id=?",live.ID).Error;err!=nil{t.Fatal(err)}
 if row.Status!="start"||row.MediaCheckToken==nil||*row.MediaCheckToken!=newer||row.SignalExpiresAt==nil||!row.SignalExpiresAt.Equal(newerDeadline){t.Fatal("stale inspection overwrote newer claim",row)}
}

func TestStaleCleanupClaimMySQL(t *testing.T){
 db,_,live:=mongoCommentFixture(t)
 ctx,cancel:=context.WithTimeout(context.Background(),12*time.Second);defer cancel()
 if err:=db.Model(&live).Updates(map[string]any{"status":"end","media_cleanup_due_at":gorm.Expr("UTC_TIMESTAMP(3)")}).Error;err!=nil{t.Fatal(err)}
 entered,release:=make(chan struct{}),make(chan struct{})
 var once sync.Once
 unblock:=func(){once.Do(func(){close(release)})}
 srv:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){close(entered);<-release;w.Write([]byte("{}"))}))
 defer srv.Close();defer unblock()
 t.Setenv("APP_ENV","test");t.Setenv("LIVEKIT_URL","ws://fixture.invalid");t.Setenv("LIVEKIT_API_URL",srv.URL)
 t.Setenv("LIVEKIT_API_KEY","fixture");t.Setenv("LIVEKIT_API_SECRET","fixture-secret")
 type result struct{closed bool;err error}
 done:=make(chan result,1)
 go func(){closed,err:=tryLiveCleanup(ctx,live.ID,false);done<-result{closed,err}}()
 select{case <-entered:case <-ctx.Done():t.Fatal("worker did not reach DeleteRoom")}
 newer:=uuid.NewString()
 update,stop:=context.WithTimeout(ctx,2*time.Second)
 err:=db.WithContext(update).Model(&live).Updates(map[string]any{"media_cleanup_token":newer,"media_cleanup_lease_until":gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 30 SECOND")}).Error
 stop();if err!=nil{t.Fatal("cleanup held SQL lock across media call",err)}
 unblock()
 select{case r:=<-done:if r.closed||r.err!=nil{t.Fatal("stale cleanup marked complete",r)};case <-ctx.Done():t.Fatal("old worker hung")}
 var row models.Livestream
 if err:=db.Take(&row,"id=?",live.ID).Error;err!=nil{t.Fatal(err)}
 if row.MediaCleanupDoneAt!=nil||row.MediaCleanupToken==nil||*row.MediaCleanupToken!=newer{t.Fatal("stale cleanup changed new claim",row)}
}

func TestCommentEndContentionMongoFailureMySQL(t *testing.T){
 db,collection,live:=mongoCommentFixture(t)
 ctx,cancel:=context.WithTimeout(context.Background(),12*time.Second);defer cancel()
 if err:=collection.Database().RunCommand(ctx,bson.D{{Key:"collMod",Value:collection.Name()},{Key:"validator",Value:bson.M{"reject_writes":bson.M{"$exists":true}}}}).Err();err!=nil{t.Fatal(err)}
 entered,release:=make(chan struct{}),make(chan struct{})
 var once sync.Once
 unblock:=func(){once.Do(func(){close(release)})}
 defer unblock()
 // Pause after SELECT FOR UPDATE returns, before the Mongo operation.
 // The other transaction uses Raw/Scan, not this query callback.
 name:="test:comment_lock_barrier"
 var hookOnce sync.Once
 if err:=db.Callback().Query().After("gorm:query").Register(name,func(tx *gorm.DB){
  if tx.Error==nil&&tx.Statement.Schema!=nil&&tx.Statement.Schema.Table==db.NamingStrategy.TableName("Livestream"){
   hookOnce.Do(func(){close(entered);<-release})
  }
 });err!=nil{t.Fatal(err)}
 done:=make(chan error,1)
 completed:=false
 defer func(){unblock();if !completed{select{case <-done:case <-ctx.Done():}};db.Callback().Query().Remove(name)}()
 go func(){_,err:=AddLivestreamComment(ctx,live.ID,uuid.NewString(),"viewer","Mongo rejects");done<-err}()
 select{case <-entered:case <-ctx.Done():t.Fatal("comment did not reach locked read")}
 // Use MySQL NOWAIT to prove the lock is held without flaky wall-clock
 // assumptions. This is a competing end-like write on the same live.
 err:=db.WithContext(ctx).Transaction(func(tx *gorm.DB)error{
  var row models.Livestream
  return tx.Raw("SELECT id FROM ? WHERE id=? FOR UPDATE NOWAIT",clause.Table{Name:db.NamingStrategy.TableName("Livestream")},live.ID).Scan(&row).Error
 })
 var mysqlErr *driver.MySQLError
 if !errors.As(err,&mysqlErr)||mysqlErr.Number!=3572{t.Fatal("expected row lock conflict",err)}
 unblock()
 select{case err:=<-done:completed=true;if err==nil{t.Fatal("failed Mongo write acknowledged")};case <-ctx.Done():t.Fatal("comment did not release lock")}
 if err:=db.WithContext(ctx).Model(&live).Update("status","end").Error;err!=nil{t.Fatal("end blocked after Mongo failure",err)}
 if n,err:=collection.CountDocuments(ctx,bson.M{});err!=nil||n!=0{t.Fatal("rejected comment persisted",n,err)}
 if _,err:=AddLivestreamComment(ctx,live.ID,uuid.NewString(),"viewer","after end");err==nil||err.Error()!="livestream_not_active"{t.Fatal("ended room accepted comment",err)}
}
