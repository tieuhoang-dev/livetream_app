package livekit_test

import (
 "context"
 "net"
 "net/url"
 "net/http"
 "net/http/httptest"
 "github.com/twitchtv/twirp"
 "os"
 "strings"
 "testing"
 "time"

 "github.com/go-sql-driver/mysql"
 "github.com/google/uuid"
 "github.com/livekit/protocol/livekit"
 lksdk "github.com/livekit/server-sdk-go/v2"
 "github.com/pion/webrtc/v4"
 "github.com/pion/webrtc/v4/pkg/media"
 gmysql "gorm.io/driver/mysql"
 "gorm.io/gorm"
 "gorm.io/gorm/logger"
 "livesteam_app/config"
 "livesteam_app/controller/services"
 "livesteam_app/internal/session"
 "livesteam_app/models"
)

func must(t *testing.T,err error){t.Helper();if err!=nil{t.Fatal(err)}}
func waitFor(t *testing.T,description string,fn func()bool){
 t.Helper()
 deadline:=time.Now().Add(10*time.Second)
 for time.Now().Before(deadline){if fn(){return};time.Sleep(100*time.Millisecond)}
 t.Fatal("timed out:",description)
}

func TestRealLiveKitMediaLifecycle(t *testing.T){
 if os.Getenv("TEST_REAL_MEDIA")!="1"{t.Fatal("run through go run ./cmd/test -media")}
 dsn:=os.Getenv("TEST_MYSQL_DSN")
 sqlcfg,err:=mysql.ParseDSN(dsn);must(t,err)
 host,_,err:=net.SplitHostPort(sqlcfg.Addr);must(t,err)
 if net.ParseIP(host)==nil||!net.ParseIP(host).IsLoopback()||sqlcfg.Net!="tcp"||sqlcfg.DBName!="livestream_test"{t.Fatal("refusing non-disposable MySQL")}
 ws,api,key,secret:=os.Getenv("LIVEKIT_URL"),os.Getenv("LIVEKIT_API_URL"),os.Getenv("LIVEKIT_API_KEY"),os.Getenv("LIVEKIT_API_SECRET")
 u,err:=url.Parse(ws);must(t,err)
 mode:=os.Getenv("TEST_MEDIA_MODE")
 if u.Path!=""||u.User!=nil||u.RawQuery!=""||u.ForceQuery||u.Fragment!=""||u.Opaque!=""{t.Fatal("invalid media origin")}
 switch mode{
 case "local":
  if u.Scheme!="ws"||u.Hostname()!="127.0.0.1"||u.Port()==""||api!="http://"+u.Host||!strings.HasPrefix(key,"test")||len(secret)<64{t.Fatal("refusing non-isolated local media server")}
 case "cloud":
  if u.Scheme!="wss"||!strings.HasSuffix(u.Hostname(),".livekit.cloud")||u.Host!=u.Hostname()||api!="https://"+u.Host||key==""||len(secret)<32{t.Fatal("refusing non-Cloud test server")}
 default:t.Fatal("unknown media test mode")
 }
 ctx,cancel:=context.WithTimeout(context.Background(),3*time.Minute);defer cancel()
 admin:=lksdk.NewRoomServiceClient(api,key,secret)
 list,err:=admin.ListRooms(ctx,&livekit.ListRoomsRequest{});must(t,err)
 if len(list.Rooms)!=0{t.Fatal("media server must be empty")}
 t.Setenv("JWT_SECRET","real-media-test-only-credential")
 db,err:=gorm.Open(gmysql.Open(dsn),&gorm.Config{DisableForeignKeyConstraintWhenMigrating:true,Logger:logger.Default.LogMode(logger.Silent)});must(t,err)
 pool,err:=db.DB();must(t,err);defer pool.Close()
 config.DB=db
 must(t,models.MigrateAll(db))
 // The standard suite should remove its fixtures before this separate
 // process starts. Do not scan or delete unrelated active test rooms.
 var active int64
 must(t,db.Model(&models.Livestream{}).Where("status=?","start").Count(&active).Error)
 if active!=0{t.Fatal("prior test left active livestreams",active)}
 makeUser:=func()models.User{
  id:=uuid.NewString()
  u:=models.User{ID:id,Username:id,Email:id+"@example.invalid",PasswordHash:"fixture",IsVerified:true,Status:"active",Role:"user"}
  must(t,db.Create(&u).Error)
  return u
 }
 seller,buyer:=makeUser(),makeUser()
 owner,err:=session.Create(ctx,seller,"127.0.0.1","real-media");must(t,err)
 viewer,err:=session.Create(ctx,buyer,"127.0.0.1","real-media");must(t,err)
 live,err:=services.CreateLivestream(ctx,seller.ID,"Real media verification");must(t,err)
 roomName:="livemart-"+live.ID
 // Only our generated UUID room is deleted by this defer. Cloud is not
 // destroyed by the runner. Report cleanup failures instead of hiding them.
 defer func(){
  cleanup,stop:=context.WithTimeout(context.Background(),10*time.Second);defer stop()
  if _,e:=admin.DeleteRoom(cleanup,&livekit.DeleteRoomRequest{Room:roomName});e!=nil{
   if te,ok:=e.(twirp.Error);!ok||te.Code()!=twirp.NotFound{t.Error("test room cleanup failed; remove test room manually:",roomName)}
  }
 }()
 issue:=func(user models.User,pair session.Pair,publish bool)services.LiveMediaSession{
  token,err:=services.CreateLiveMediaSession(ctx,live.ID,user.ID,pair.SessionID,publish);must(t,err);return token
 }
 pubToken:=issue(seller,owner,true)
 viewToken:=issue(buyer,viewer,false)
 if _,err:=services.CreateLiveMediaSession(ctx,live.ID,buyer.ID,viewer.SessionID,true);err==nil||err.Error()!="forbidden"{t.Fatal("viewer issued publisher token",err)}
 publisher,err:=lksdk.ConnectToRoomWithToken(ws,pubToken.Token,lksdk.NewRoomCallback());must(t,err);defer publisher.Disconnect()
 packets:=make(chan struct{},1)
 cb:=lksdk.NewRoomCallback()
 cb.OnTrackSubscribed=func(track *webrtc.TrackRemote,_ *lksdk.RemoteTrackPublication,_ *lksdk.RemoteParticipant){
  go func(){if packet,_,err:=track.ReadRTP();err==nil&&len(packet.Payload)>0{select{case packets<-struct{}{}:default:}}}()
 }
 watching,err:=lksdk.ConnectToRoomWithToken(ws,viewToken.Token,cb);must(t,err);defer watching.Disconnect()
 pubID,viewerID:=publisher.LocalParticipant.Identity(),watching.LocalParticipant.Identity()
 if publisher.Name()!=roomName||watching.Name()!=roomName||pubID==viewerID{t.Fatal("wrong room/identity")}
 track,err:=webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType:webrtc.MimeTypeOpus,ClockRate:48000,Channels:2},"fixture-audio","fixture");must(t,err)
 _,err=publisher.LocalParticipant.PublishTrack(track,&lksdk.TrackPublicationOptions{Name:"fixture",Source:livekit.TrackSource_MICROPHONE});must(t,err)
 // Real RTP, not just a successful signaling response. Encoded Opus silence
 // is generated locally, no microphone or camera access required.
 sampleCtx,stopSamples:=context.WithCancel(ctx)
 sampleDone:=make(chan struct{})
 go func(){defer close(sampleDone);tick:=time.NewTicker(20*time.Millisecond);defer tick.Stop();for{select{case <-sampleCtx.Done():return;case <-tick.C:if err:=track.WriteSample(media.Sample{Data:[]byte{0xf8,0xff,0xfe},Duration:20*time.Millisecond});err!=nil{return}}}}()
 defer func(){stopSamples();<-sampleDone}()
 select{case <-packets:t.Log("real publisher RTP received by viewer");case <-time.After(25*time.Second):t.Fatal("viewer did not receive RTP")}
 participant:=func(id string)*livekit.ParticipantInfo{
  c,stop:=context.WithTimeout(ctx,2*time.Second);defer stop()
  resp,e:=admin.ListParticipants(c,&livekit.ListParticipantsRequest{Room:roomName})
  if e!=nil{
   if twerr,ok:=e.(twirp.Error);ok&&twerr.Code()==twirp.NotFound{return nil}
   t.Fatal("real ListParticipants failed:",e)
  }
  for _,p:=range resp.Participants{if p.Identity==id{return p}}
  return nil
 }
 waitFor(t,"publisher active track",func()bool{p:=participant(pubID);return p!=nil&&p.State==livekit.ParticipantInfo_ACTIVE&&len(p.Tracks)>0})
 v:=participant(viewerID)
 if v==nil||v.Permission==nil||v.Permission.CanPublish||!v.Permission.CanSubscribe{t.Fatal("viewer media permission mismatch")}
 blocked,err:=webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType:webrtc.MimeTypeOpus,ClockRate:48000,Channels:2},"denied","fixture");must(t,err)
 if _,e:=watching.LocalParticipant.PublishTrack(blocked,&lksdk.TrackPublicationOptions{Source:livekit.TrackSource_MICROPHONE});e==nil{t.Fatal("real media server accepted viewer publish")}
 if v=participant(viewerID);v==nil||len(v.Tracks)!=0{t.Fatal("viewer published unauthorized track or disappeared")}
 now:=time.Now().UTC().Truncate(time.Second)
 must(t,services.ReconcileLivestreams(ctx,now))
 var row models.Livestream
 must(t,db.Take(&row,"id=?",live.ID).Error)
 if row.LastSignalAt==nil||!row.LastSignalAt.Equal(now){t.Fatal("real media failed to renew presence")}
 must(t,session.Revoke(ctx,buyer.ID,viewer.SessionID,viewer.SessionID))
 if _,e:=services.CreateLiveMediaSession(ctx,live.ID,buyer.ID,viewer.SessionID,false);e==nil||e.Error()!="invalid_session"{t.Fatal("revoked viewer got new token")}
 must(t,services.ReconcileLivestreams(ctx,now.Add(time.Second)))
 waitFor(t,"revoked viewer removed",func()bool{return participant(viewerID)==nil})
 if participant(pubID)==nil{t.Fatal("valid publisher removed")}
 // Self-hosted versions can accept cached JWTs. Rejection is also safe;
 // acceptance requires another successful enforcement pass.
 replay,err:=lksdk.ConnectToRoomWithToken(ws,viewToken.Token,lksdk.NewRoomCallback())
 if err==nil{
  defer replay.Disconnect()
  waitFor(t,"replayed viewer joins",func()bool{return participant(viewerID)!=nil})
  must(t,services.ReconcileLivestreams(ctx,now.Add(2*time.Second)))
  waitFor(t,"replayed viewer removed",func()bool{return participant(viewerID)==nil})
  t.Log("cached viewer token replay observed and removed")
 }else{t.Log("cached viewer reconnect failed; no successful replay observed (failure alone does not prove token revocation)")}
 // Revoke current publisher, not merely a stale generation.
 must(t,session.Revoke(ctx,seller.ID,owner.SessionID,owner.SessionID))
 must(t,services.ReconcileLivestreams(ctx,now.Add(3*time.Second)))
 waitFor(t,"revoked publisher removed",func()bool{return participant(pubID)==nil})
 must(t,db.Take(&row,"id=?",live.ID).Error)
 if row.LastSignalAt==nil||!row.LastSignalAt.Before(now.Add(3*time.Second)){t.Fatal("revoked publisher renewed live")}
 // Simulate control-channel failure with a local 503 endpoint.
 // The real server remains up. SQL end must commit, then durable retry
 // must close the real room when the control API is restored.
 unavailable:=httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){w.WriteHeader(http.StatusServiceUnavailable)}))
 defer unavailable.Close()
 t.Setenv("LIVEKIT_API_URL",unavailable.URL)
 _,closed,err:=services.EndLivestreamAndMedia(seller.ID,live.ID);must(t,err)
 if closed{t.Fatal("unavailable control API reported success")}
 must(t,db.Take(&row,"id=?",live.ID).Error)
 if row.Status!="end"||row.MediaCleanupDoneAt!=nil||row.MediaCleanupAttempts<1{t.Fatal("durable cleanup not pending")}
 t.Setenv("LIVEKIT_API_URL",api)
 must(t,db.Model(&row).Update("media_cleanup_due_at",gorm.Expr("UTC_TIMESTAMP(3)")).Error)
 must(t,services.ReconcileMediaCleanup(ctx))
 must(t,db.Take(&row,"id=?",live.ID).Error)
 if row.MediaCleanupDoneAt==nil{t.Fatal("real cleanup did not complete")}
 absent:=func()bool{
  c,stop:=context.WithTimeout(ctx,2*time.Second);defer stop()
  res,e:=admin.ListRooms(c,&livekit.ListRoomsRequest{});if e!=nil{return false}
  for _,r:=range res.Rooms{if r.Name==roomName{return false}};return true
 }
 waitFor(t,"ended room gone",absent)
 // Real cached publisher replay after end: if it recreates the room, sweep
 // must enqueue it again. Do not mistake permanent rejection for a failure.
 replayPub,e:=lksdk.ConnectToRoomWithToken(ws,pubToken.Token,lksdk.NewRoomCallback())
 if e==nil{
  defer replayPub.Disconnect()
  waitFor(t,"ended room recreated",func()bool{return !absent()})
  // The standard suite may have left a still-valid sweep lease in the
  // disposable DB. No standard-suite workers remain in this process.
  must(t,db.Where("id=?","media_sweep").Delete(&models.LiveCoordination{}).Error)
  must(t,services.ReconcileMediaRegistry(ctx))
  must(t,services.ReconcileMediaCleanup(ctx))
  waitFor(t,"recreated ended room removed",absent)
  t.Log("cached publisher token recreated ended room; sweep closed it")
 }else{t.Log("cached publisher reconnect failed after end; no successful replay observed")}
 t.Log("real LiveKit lifecycle verified, mode:",mode)
}
