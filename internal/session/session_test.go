package session

import (
	"context"
	"bytes"
	"strings"
	"livesteam_app/internal/audit"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"livesteam_app/config"
	"livesteam_app/models"
	"livesteam_app/utils"
)

func TestRefreshTokenHash(t *testing.T){
	row,raw,err:=newRefresh(models.Session{ID:uuid.NewString(),ExpiresAt:time.Now().Add(TTL)})
	if err!=nil||len(raw)!=43||len(row.TokenHash)!=32{t.Fatal("bad token generation",err)}
	hash,err:=refreshHash(raw)
	if err!=nil||string(hash)!=string(row.TokenHash){t.Fatal("hash mismatch")}
	for _,bad:=range []string{"","abc",raw+"=",raw[:42]+"!"}{if _,err:=refreshHash(bad);!errors.Is(err,ErrInvalid){t.Fatal("accepted malformed refresh")}}
}

func TestSessionIntegration(t *testing.T){
	dsn:=os.Getenv("TEST_MYSQL_DSN")
	if dsn==""{t.Skip("set TEST_MYSQL_DSN")}
	t.Setenv("JWT_SECRET","session-test-only")
	db,err:=gorm.Open(mysql.Open(dsn),&gorm.Config{DisableForeignKeyConstraintWhenMigrating:true,Logger:logger.Default.LogMode(logger.Silent)})
	if err!=nil{t.Fatal(err)}
	sqlDB,err:=db.DB();if err!=nil{t.Fatal(err)}
	t.Cleanup(func(){sqlDB.Close()})
	if err=models.MigrateAll(db);err!=nil{t.Fatal(err)}
	oldDB,oldRedis,oldHub:=config.DB,config.RedisClient,config.Realtime
	config.DB,config.RedisClient,config.Realtime=db,nil,nil
	t.Cleanup(func(){config.DB,config.RedisClient,config.Realtime=oldDB,oldRedis,oldHub})
	ctx:=context.Background()
	newUser:=func()models.User{
		id:=uuid.NewString()
		u:=models.User{ID:id,Username:id,Email:id+"@example.invalid",PasswordHash:"fixture-hash",Role:"user",Status:"active",IsVerified:true}
		if err:=db.Create(&u).Error;err!=nil{t.Fatal(err)}
		t.Cleanup(func(){
			db.Exec("DELETE FROM refresh_tokens WHERE session_id IN (SELECT id FROM sessions WHERE user_id = ?)",id)
			db.Where("user_id = ?",id).Delete(&models.Session{})
			db.Where("id = ?",id).Delete(&models.User{})
		})
		return u
	}
	create:=func(u models.User)Pair{p,e:=Create(ctx,u,"127.0.0.1","test");if e!=nil{t.Fatal(e)};return p}
	t.Run("rotation replay and isolation",func(t *testing.T){
		var auditLogs bytes.Buffer
		oldAudit:=audit.SwapLogger(audit.New(&auditLogs,60));defer audit.SwapLogger(oldAudit)
		u:=newUser();p:=create(u);other:=create(u)
		claims,e:=utils.ParseAccessToken(p.Access);if e!=nil||claims.SessionID!=p.SessionID{t.Fatal("invalid access",e)}
		next,e:=Rotate(ctx,p.Refresh);if e!=nil||next.Refresh==p.Refresh||next.SessionID!=p.SessionID{t.Fatal("rotation failed",e)}
		if _,e=Rotate(ctx,p.Refresh);!errors.Is(e,ErrInvalid){t.Fatal("replay accepted",e)}
		if _,e=Rotate(ctx,next.Refresh);!errors.Is(e,ErrInvalid){t.Fatal("family not revoked",e)}
		if e=Validate(ctx,u.ID,p.SessionID);!errors.Is(e,ErrInvalid){t.Fatal("session not revoked",e)}
		if e=Validate(ctx,u.ID,other.SessionID);e!=nil{t.Fatal("unrelated session revoked",e)}
		if _,e=utils.ParseAccessToken(p.Access);e!=nil{t.Fatal("ordinary JWT should remain valid until expiry",e)}
		for _,event:=range []string{"login_success","refresh_token_reuse","session_revoked"}{if !strings.Contains(auditLogs.String(),"\"event\":\""+event+"\""){t.Fatal("missing committed event",event)}}
		for _,secret:=range []string{p.Access,p.Refresh,next.Refresh,u.PasswordHash,u.Email}{if strings.Contains(auditLogs.String(),secret){t.Fatal("secret in audit")}}
	})
	t.Run("concurrent rotation",func(t *testing.T){
		u:=newUser();p:=create(u)
		var ok,invalid,unexpected atomic.Int32
		var wg sync.WaitGroup
		for i:=0;i<2;i++{wg.Add(1);go func(){defer wg.Done();_,e:=Rotate(ctx,p.Refresh);switch{case e==nil:ok.Add(1);case errors.Is(e,ErrInvalid):invalid.Add(1);default:unexpected.Add(1)}}()}
		wg.Wait()
		if ok.Load()!=1||invalid.Load()!=1||unexpected.Load()!=0{t.Fatalf("rotation outcomes %d %d %d",ok.Load(),invalid.Load(),unexpected.Load())}
		if e:=Validate(ctx,u.ID,p.SessionID);!errors.Is(e,ErrInvalid){t.Fatal("concurrent replay not revoked",e)}
	})
	t.Run("session cap logout and ownership",func(t *testing.T){
		u,foreign:=newUser(),newUser();first:=create(u);p:=first
		for i:=0;i<MaxSessions;i++{p=create(u)}
		if e:=Validate(ctx,u.ID,first.SessionID);!errors.Is(e,ErrInvalid){t.Fatal("oldest session retained",e)}
		list,e:=List(ctx,u.ID);if e!=nil||len(list)!=MaxSessions{t.Fatal("session cap failed",e,len(list))}
		f:=create(foreign)
		if e:=Revoke(ctx,u.ID,p.SessionID,f.SessionID);e!=nil{t.Fatal(e)}
		if e:=Validate(ctx,foreign.ID,f.SessionID);e!=nil{t.Fatal("foreign session revoked",e)}
		if e:=Revoke(ctx,u.ID,p.SessionID,"");e!=nil{t.Fatal(e)}
		if e:=Validate(ctx,u.ID,p.SessionID);!errors.Is(e,ErrInvalid){t.Fatal("logout all failed",e)}
	})
	t.Run("expired and stale password",func(t *testing.T){
		u:=newUser();p:=create(u)
		if e:=db.Model(&models.Session{}).Where("id = ?",p.SessionID).Update("expires_at",time.Now().Add(-time.Minute)).Error;e!=nil{t.Fatal(e)}
		if _,e:=Rotate(ctx,p.Refresh);!errors.Is(e,ErrInvalid){t.Fatal("expired session refreshed",e)}
		if e:=db.Model(&models.User{}).Where("id = ?",u.ID).Update("password_hash","new-hash").Error;e!=nil{t.Fatal(e)}
		if _,e:=Create(ctx,u,"","");!errors.Is(e,ErrInvalid){t.Fatal("stale password issued session",e)}
	})
}

func TestRevocationPubSub(t *testing.T){
	addr:=os.Getenv("TEST_REDIS_ADDR");if addr==""{t.Skip("set TEST_REDIS_ADDR")}
	ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
	rdb:=redis.NewClient(&redis.Options{Addr:addr});defer rdb.Close()
	old,oldHub:=config.RedisClient,config.Realtime;config.RedisClient,config.Realtime=rdb,nil
	defer func(){config.RedisClient,config.Realtime=old,oldHub}()
	sub:=rdb.Subscribe(ctx,RevocationChannel);defer sub.Close()
	if _,err:=sub.Receive(ctx);err!=nil{t.Fatal(err)}
	sid:=uuid.NewString();Notify([]string{sid})
	msg,err:=sub.ReceiveMessage(ctx);if err!=nil||msg.Payload!=sid{t.Fatal("missing revocation event",err)}
}
