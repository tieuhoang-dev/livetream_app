package services

import (
 "livesteam_app/internal/observability"
	"context"
	"log"
	"sync"
	"sync/atomic"
	"errors"
	"github.com/google/uuid"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"livesteam_app/config"
	"livesteam_app/models"
)

const LiveSignalGrace = 90 * time.Second
const liveSignalCheckInterval = 15 * time.Second

// RunLivestreamLifecycle observes the media server, not the chat connection.
// A browser with an open WebSocket but no published media cannot keep a live up.
func RunLivestreamLifecycle(ctx context.Context) {
	tick := time.NewTicker(liveSignalCheckInterval)
	defer tick.Stop()
	for {
		if err := reconcileLiveBatch(ctx, time.Now(),true); err != nil && ctx.Err() == nil {
			log.Printf("Live lifecycle: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// ReconcileLivestreams is an explicit bounded pass; the worker additionally
// honors persisted due dates. Both paths use per-live fenced leases.
func ReconcileLivestreams(ctx context.Context,now time.Time)error{
 return reconcileLiveBatch(ctx,now,false)
}
const liveBatchSize=32
func reconcileLiveBatch(parent context.Context,now time.Time,scheduled bool)error{
 ctx,cancel:=context.WithTimeout(parent,75*time.Second);defer cancel()
 db:=config.DB.WithContext(ctx)
 var lives []models.Livestream
 q:=db.Select("id","seller_id","signal_expires_at").Where("status = ?","start").Where("(media_check_lease_until IS NULL OR media_check_lease_until <= UTC_TIMESTAMP(3))")
 if scheduled{q=q.Where("(media_check_due_at IS NULL OR media_check_due_at <= UTC_TIMESTAMP(3))")}
 if err:=q.Order("media_check_due_at ASC,id ASC").Limit(liveBatchSize).Find(&lives).Error;err!=nil{return err}
 jobs:=make(chan models.Livestream)
 var wg sync.WaitGroup
 var failures atomic.Int64
 for i:=0;i<4;i++{
  wg.Add(1)
  go func(){
   defer wg.Done()
   for live:=range jobs{
    if err:=checkClaimedLive(ctx,live.ID,now,scheduled);err!=nil&&ctx.Err()==nil{failures.Add(1)}
   }
  }()
 }
 for _,live:=range lives{
  select{case jobs<-live:case <-ctx.Done():close(jobs);wg.Wait();return ctx.Err()}
 }
 close(jobs);wg.Wait()
 if n:=failures.Load();n>0&&ctx.Err()==nil{log.Printf("Live lifecycle inspection incomplete for %d rooms",n)}
 return ctx.Err()
}
func checkClaimedLive(ctx context.Context,id string,now time.Time,scheduled bool)(result error){
 started:=time.Now();defer func(){observability.Default.Observe("worker","live_inspection",observability.Result(result),time.Since(started))}()
 db:=config.DB.WithContext(ctx)
 token:=uuid.NewString()
 q:=db.Model(&models.Livestream{}).Where("id=? AND status=? AND (media_check_lease_until IS NULL OR media_check_lease_until <= UTC_TIMESTAMP(3))",id,"start")
 if scheduled{q=q.Where("(media_check_due_at IS NULL OR media_check_due_at <= UTC_TIMESTAMP(3))")}
 res:=q.Updates(map[string]any{"media_check_token":token,"media_check_lease_until":gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 30 SECOND")})
 if res.Error!=nil||res.RowsAffected==0{return res.Error}
 // Release only our claim. A crash leaves a bounded lease; stale workers
 // cannot update the presence deadline or close the live after takeover.
 defer func(){
  release,cancel:=context.WithTimeout(context.Background(),2*time.Second);defer cancel()
  config.DB.WithContext(release).Model(&models.Livestream{}).Where("id=? AND media_check_token=?",id,token).Updates(map[string]any{
   "media_check_token":nil,"media_check_lease_until":nil,"media_check_due_at":gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 15 SECOND"),
  })
 }()
 deadline:=now.Add(LiveSignalGrace)
 if err:=db.Model(&models.Livestream{}).Where("id=? AND media_check_token=? AND status=? AND signal_expires_at IS NULL",id,token,"start").Update("signal_expires_at",deadline).Error;err!=nil{return err}
 present,inspectErr:=inspectLiveMedia(ctx,id)
 if ctx.Err()!=nil{return ctx.Err()}
 if present{
  err:=db.Model(&models.Livestream{}).Where("id=? AND status=? AND media_check_token=? AND media_check_lease_until > UTC_TIMESTAMP(3) AND (last_signal_at IS NULL OR last_signal_at < ?)",id,"start",token,now).Updates(map[string]any{"last_signal_at":now,"signal_expires_at":deadline}).Error
  return errors.Join(err,inspectErr)
 }
 ended,err:=endExpiredClaimedLivestream(ctx,id,now,token)
 if err!=nil{return err}
 if ended{
  // Durable cleanup is already pending in the committed SQL row. A
  // best-effort immediate attempt preserves existing end semantics.
  _,cleanupErr:=tryLiveCleanup(ctx,id,false)
  return errors.Join(inspectErr,cleanupErr)
 }
 return inspectErr
}

func endExpiredClaimedLivestream(ctx context.Context, id string, now time.Time, token string) (bool, error) {
	ended := false
	err := businessTransaction(config.DB.WithContext(ctx), func(tx *gorm.DB) error {
		ended = false
		var live models.Livestream
		// Use the same row lock and inventory path as an explicit live.end.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&live, "id = ?", id).Error; err != nil {
			return err
		}
		if live.MediaCheckToken==nil||*live.MediaCheckToken!=token{return nil}
 var valid int64
 if err:=tx.Model(&models.Livestream{}).Where("id=? AND media_check_token=? AND media_check_lease_until > UTC_TIMESTAMP(3)",id,token).Count(&valid).Error;err!=nil{return err}
 if valid!=1{return nil}
 if live.ID == "" || live.Status != "start" || live.SignalExpiresAt == nil || live.SignalExpiresAt.After(now) {
			return nil
		}
		if err := finishLivestream(tx, &live); err != nil {
			return err
		}
		ended = true
		return nil
	})
	if err == nil && ended {
		liveChanged(id)
		shippingChanged(id)
	}
	return ended, err
}

func EndOwnedLivestreams(userID string) ([]string, bool, error) {
	var ids []string
	if err := config.DB.Model(&models.Livestream{}).Where("seller_id = ? AND status = ?", userID, "start").Order("id").Pluck("id", &ids).Error; err != nil {
		return nil, false, err
	}
	// Finish SQL for every live before waiting on media cleanup.
	for _, id := range ids {
		if _, err := EndLivestream(userID, id); err != nil {
			return nil, false, err
		}
	}
	closed := true
	for _, id := range ids {
		if done,err := tryLiveCleanup(context.Background(),id,true); err != nil||!done {
			closed = false
			log.Printf("Live %s logout media cleanup: %v", id, err)
		}
	}
	return ids, closed, nil
}
