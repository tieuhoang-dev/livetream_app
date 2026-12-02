package services

import (
 "livesteam_app/internal/observability"
 "context"
 "encoding/json"
 "errors"
 "io"
 "log"
 "net/http"
 "strings"
 "sync"
 "time"

 "github.com/golang-jwt/jwt/v5"
 "github.com/google/uuid"
 "gorm.io/gorm"
 "gorm.io/gorm/clause"
 "livesteam_app/config"
 "livesteam_app/internal/security"
 "livesteam_app/models"
)

func cleanupDelay(attempt int)time.Duration{
 if attempt<1{attempt=1}
 if attempt>7{attempt=7}
 d:=5*time.Second*time.Duration(1<<(attempt-1))
 if d>5*time.Minute{return 5*time.Minute}
 return d
}

// An ended row is the durable job. Claim in one conditional statement; never
// hold SQL locks across external requests. The token fences completion.
func tryLiveCleanup(parent context.Context,id string,force bool)(completed bool,result error){
 started:=time.Now();defer func(){outcome:="pending_or_unclaimed";if result!=nil{outcome="error"}else if completed{outcome="complete_or_already_done"};observability.Default.Observe("worker","live_cleanup",outcome,time.Since(started))}()
 ctx,cancel:=context.WithTimeout(parent,10*time.Second);defer cancel()
 db:=config.DB.WithContext(ctx)
 token:=uuid.NewString()
 q:=db.Model(&models.Livestream{}).Where("id=? AND status=? AND media_cleanup_done_at IS NULL AND (media_cleanup_lease_until IS NULL OR media_cleanup_lease_until <= UTC_TIMESTAMP(3))",id,"end")
 if !force{q=q.Where("(media_cleanup_due_at IS NULL OR media_cleanup_due_at <= UTC_TIMESTAMP(3))")}
 res:=q.Updates(map[string]any{"media_cleanup_token":token,"media_cleanup_lease_until":gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 30 SECOND")})
 if res.Error!=nil{return false,res.Error}
 if res.RowsAffected==0{
  var n int64
  err:=db.Model(&models.Livestream{}).Where("id=? AND status=? AND media_cleanup_done_at IS NOT NULL",id,"end").Count(&n).Error
  return n==1,err
 }
 var row models.Livestream
 if err:=db.Select("id","media_cleanup_attempts").Take(&row,"id=? AND media_cleanup_token=?",id,token).Error;err!=nil{return false,err}
 err:=closeLiveMediaRoom(ctx,id)
 // Finalize even if the caller cancelled. Expired claims remain retryable.
 finish,stop:=context.WithTimeout(context.Background(),2*time.Second);defer stop()
 updates:=map[string]any{"media_cleanup_token":nil,"media_cleanup_lease_until":nil}
 if err==nil{updates["media_cleanup_done_at"]=gorm.Expr("UTC_TIMESTAMP(3)");updates["media_cleanup_due_at"]=nil}else{
  attempts:=row.MediaCleanupAttempts
  if attempts<1000000{attempts++}
  updates["media_cleanup_attempts"]=attempts
  updates["media_cleanup_due_at"]=gorm.Expr("TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(3))",int(cleanupDelay(attempts)/time.Second))
 }
 res=config.DB.WithContext(finish).Model(&models.Livestream{}).Where("id=? AND status=? AND media_cleanup_token=? AND media_cleanup_lease_until > UTC_TIMESTAMP(3)",id,"end",token).Updates(updates)
 return err==nil&&res.Error==nil&&res.RowsAffected==1,errors.Join(err,res.Error)
}

func ReconcileMediaCleanup(parent context.Context)error{
 ctx,cancel:=context.WithTimeout(parent,45*time.Second);defer cancel()
 var ids []string
 if err:=config.DB.WithContext(ctx).Model(&models.Livestream{}).Where("status=? AND media_cleanup_done_at IS NULL AND (media_cleanup_due_at IS NULL OR media_cleanup_due_at <= UTC_TIMESTAMP(3)) AND (media_cleanup_lease_until IS NULL OR media_cleanup_lease_until <= UTC_TIMESTAMP(3))","end").Order("media_cleanup_due_at ASC,id ASC").Limit(32).Pluck("id",&ids).Error;err!=nil{return err}
 jobs:=make(chan string)
 var wg sync.WaitGroup
 for i:=0;i<4;i++{wg.Add(1);go func(){defer wg.Done();for id:=range jobs{if _,err:=tryLiveCleanup(ctx,id,false);err!=nil&&ctx.Err()==nil{log.Print("Live cleanup retry pending")}}}()}
 for _,id:=range ids{select{case jobs<-id:case <-ctx.Done():close(jobs);wg.Wait();return ctx.Err()}}
 close(jobs);wg.Wait()
 return ctx.Err()
}

// ListRooms is cluster-wide, so only requeue canonical rooms belonging to
// known ended SQL livestreams. Never delete unrelated/unknown rooms.
func listedLiveRooms(ctx context.Context)(_ []string,result error){
 started:=time.Now();defer func(){observability.Default.Observe("media","list_rooms",observability.Result(result),time.Since(started))}()
 settings,err:=liveKitConfig()
 if err!=nil{return nil,err}
 token,err:=settings.sign("",jwt.MapClaims{"roomList":true})
 if err!=nil{return nil,err}
 req,err:=http.NewRequestWithContext(ctx,http.MethodPost,settings.apiURL+"/twirp/livekit.RoomService/ListRooms",strings.NewReader("{}"))
 if err!=nil{return nil,errors.New("live_media_unavailable")}
 req.Header.Set("Content-Type","application/json");req.Header.Set("Authorization","Bearer "+token)
 res,err:=liveKitHTTP.Do(req)
 if err!=nil{return nil,errors.New("live_media_unavailable")}
 defer res.Body.Close()
 if res.StatusCode!=200{return nil,errors.New("media room listing failed")}
 raw,err:=io.ReadAll(io.LimitReader(res.Body,(1<<20)+1))
 if err!=nil||len(raw)>1<<20{return nil,errors.New("media room listing too large")}
 var body struct{Rooms []struct{Name string `json:"name"`} `json:"rooms"`}
 if err:=json.Unmarshal(raw,&body);err!=nil||len(body.Rooms)>4096{return nil,errors.New("invalid media room listing")}
 ids:=make([]string,0,len(body.Rooms))
 for _,room:=range body.Rooms{if strings.HasPrefix(room.Name,"livemart-"){id:=strings.TrimPrefix(room.Name,"livemart-");if canonicalMediaID(id){ids=append(ids,id)}}}
 return ids,nil
}

// One sweep across instances per minute; a crashed leader's lease expires.
// Sweep operations are idempotent; requeue never steals in-flight cleanup.
func ReconcileMediaRegistry(parent context.Context)error{
 ctx,cancel:=context.WithTimeout(parent,20*time.Second);defer cancel()
 db:=config.DB.WithContext(ctx)
 if err:=db.Clauses(clause.OnConflict{DoNothing:true}).Create(&models.LiveCoordination{ID:"media_sweep"}).Error;err!=nil{return err}
 token:=uuid.NewString()
 res:=db.Model(&models.LiveCoordination{}).Where("id=? AND (lease_until IS NULL OR lease_until <= UTC_TIMESTAMP(3))","media_sweep").Updates(map[string]any{"lease_token":token,"lease_until":gorm.Expr("UTC_TIMESTAMP(3) + INTERVAL 60 SECOND")})
 if res.Error!=nil||res.RowsAffected==0{return res.Error}
 // GC only expired/revoked/missing auth sessions and ended/missing lives.
 // Limit each pass, never delete a currently valid active binding.
 err:=db.Exec(`DELETE FROM live_media_bindings WHERE
 NOT EXISTS (SELECT 1 FROM livestreams WHERE livestreams.id=live_media_bindings.livestream_id AND livestreams.status='start')
 OR NOT EXISTS (SELECT 1 FROM sessions WHERE sessions.id=live_media_bindings.session_id AND sessions.user_id=live_media_bindings.user_id AND sessions.revoked_at IS NULL AND sessions.expires_at > UTC_TIMESTAMP(3))
 LIMIT 500`).Error
 settings,settingsErr:=config.ReadLiveKitSettings(security.Production())
 if settingsErr!=nil{return errors.Join(err,settingsErr)}
 if !settings.Enabled{return err}
 ids,listErr:=listedLiveRooms(ctx)
 if listErr!=nil{return errors.Join(err,listErr)}
 // Bound each update and preserve pending retry/backoff.
 for i:=0;i<len(ids);i+=100{
  end:=i+100;if end>len(ids){end=len(ids)}
  if e:=db.Model(&models.Livestream{}).Where("id IN ? AND status=? AND media_cleanup_done_at IS NOT NULL",ids[i:end],"end").Updates(map[string]any{"media_cleanup_done_at":nil,"media_cleanup_due_at":gorm.Expr("UTC_TIMESTAMP(3)"),"media_cleanup_attempts":0}).Error;e!=nil{return errors.Join(err,e)}
 }
 return err
}
func RunLiveMediaCleanup(ctx context.Context){
 tick:=time.NewTicker(15*time.Second);defer tick.Stop()
 for{
  if err:=ReconcileMediaRegistry(ctx);err!=nil&&ctx.Err()==nil{log.Print("Live media registry sweep incomplete")}
  if err:=ReconcileMediaCleanup(ctx);err!=nil&&ctx.Err()==nil{log.Print("Live media cleanup pass incomplete")}
  select{case <-ctx.Done():return;case <-tick.C:}
 }
}
