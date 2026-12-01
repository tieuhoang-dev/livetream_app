// Package session owns the durable refresh-token family. Ordinary access JWT
// verification does not consult this package.
package session

import (
	"livesteam_app/internal/audit"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"livesteam_app/config"
	"livesteam_app/models"
	"livesteam_app/utils"
)

const TTL = 7*24*time.Hour
const MaxSessions = 5
const RevocationChannel = "auth:session:revoked"

var ErrInvalid = errors.New("invalid_session")
var ErrUnavailable = errors.New("session_unavailable")

type Pair struct {
	Access string
	Refresh string
	AccessExpiry time.Time
	SessionExpiry time.Time
	SessionID string
}

func db(ctx context.Context) *gorm.DB {
	return config.DB.WithContext(ctx).Session(&gorm.Session{Logger:logger.Default.LogMode(logger.Silent)})
}
func validID(id string) bool { u,e:=uuid.Parse(id); return e==nil && u!=uuid.Nil && u.String()==id }
func active(u models.User) bool { return u.IsVerified && u.Status=="active" }
func clip(s string, n int) string {
	s=strings.ToValidUTF8(s,"")
	for len(s)>n { _,size:=utf8.DecodeLastRuneInString(s); s=s[:len(s)-size] }
	return s
}
func lockUser(tx *gorm.DB, id string) (models.User,error) {
	var u models.User
	err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).First(&u,"id = ?",id).Error
	if errors.Is(err,gorm.ErrRecordNotFound) { return u,ErrInvalid }
	return u,err
}
func newRefresh(s models.Session) (models.RefreshToken,string,error) {
	b:=make([]byte,32)
	if _,err:=rand.Read(b);err!=nil{return models.RefreshToken{},"",err}
	raw:=base64.RawURLEncoding.EncodeToString(b)
	h:=sha256.Sum256(b)
	return models.RefreshToken{ID:uuid.NewString(),SessionID:s.ID,TokenHash:h[:],ExpiresAt:s.ExpiresAt},raw,nil
}
func refreshHash(raw string) ([]byte,error) {
	if len(raw)!=43{return nil,ErrInvalid}
	b,err:=base64.RawURLEncoding.Strict().DecodeString(raw)
	if err!=nil||len(b)!=32{return nil,ErrInvalid}
	h:=sha256.Sum256(b);return h[:],nil
}
func issue(tx *gorm.DB,u models.User,s models.Session)(Pair,error){
	row,raw,err:=newRefresh(s);if err!=nil{return Pair{},err}
	if err=tx.Create(&row).Error;err!=nil{return Pair{},err}
	access,exp,err:=utils.GenerateAccessToken(u.ID,s.ID,u.Role,u.Username,u.Avatar,s.ExpiresAt)
	return Pair{Access:access,Refresh:raw,AccessExpiry:exp,SessionExpiry:s.ExpiresAt,SessionID:s.ID},err
}
func revokeRows(tx *gorm.DB, userID, sid, reason string)([]string,error){
	q:=tx.Model(&models.Session{}).Where("user_id = ? AND revoked_at IS NULL",userID)
	if sid!=""{q=q.Where("id = ?",sid)}
	var ids []string
	if err:=q.Pluck("id",&ids).Error;err!=nil{return nil,err}
	if len(ids)==0{return ids,nil}
	err:=tx.Model(&models.Session{}).Where("id IN ?",ids).Updates(map[string]any{"revoked_at":time.Now().UTC(),"revoke_reason":reason}).Error
	return ids,err
}
// RevokeAllTx requires the caller to hold the users row lock, or to have
// updated that row in this transaction (password reset).
func RevokeAllTx(tx *gorm.DB, userID, reason string)([]string,error){
	return revokeRows(tx,userID,"",reason)
}
// AuditRevocations is called only after the transaction has committed.
func AuditRevocations(userID string,ids []string,reason string){
	for _,id:=range ids{audit.Record(audit.SessionRevoked,audit.Fields{UserID:userID,SessionID:id,Scope:reason})}
}
func Notify(ids []string){
	for _,id:=range ids{
		if config.Realtime!=nil{config.Realtime.RevokeSession(id)}
		if config.RedisClient!=nil{
			ctx,cancel:=context.WithTimeout(context.Background(),time.Second)
			err:=config.RedisClient.Publish(ctx,RevocationChannel,id).Err()
			cancel()
			if err!=nil{audit.Record(audit.DependencyUnavailable,audit.Fields{SessionID:id,Scope:"session",Status:503})}
		}
	}
}
func publicErr(err error) error {
	if err==nil||errors.Is(err,ErrInvalid){return err}
	return ErrUnavailable
}

// Create rechecks the previously verified password hash while holding the
// account lock. A concurrent password reset cannot create a stale session.
func Create(ctx context.Context, verified models.User, ip, agent string)(Pair,error){
	if config.DB==nil{return Pair{},ErrUnavailable}
	var pair Pair
	var revoked []string
	err:=db(ctx).Transaction(func(tx *gorm.DB)error{
		u,err:=lockUser(tx,verified.ID);if err!=nil{return err}
		if !active(u)||u.PasswordHash!=verified.PasswordHash{return ErrInvalid}
		now:=time.Now().UTC()
		var existing []models.Session
		if err:=tx.Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?",u.ID,now).Order("created_at ASC, id ASC").Find(&existing).Error;err!=nil{return err}
		for i:=0;i<=len(existing)-MaxSessions;i++{
			ids,err:=revokeRows(tx,u.ID,existing[i].ID,"session_limit");if err!=nil{return err};revoked=append(revoked,ids...)
		}
		s:=models.Session{ID:uuid.NewString(),UserID:u.ID,IPAddress:clip(ip,64),UserAgent:clip(agent,512),CreatedAt:now,LastSeenAt:now,ExpiresAt:now.Add(TTL)}
		if err:=tx.Create(&s).Error;err!=nil{return err}
		pair,err=issue(tx,u,s);return err
	})
	if err!=nil{return Pair{},publicErr(err)}
	audit.Record(audit.LoginSuccess,audit.Fields{UserID:verified.ID,SessionID:pair.SessionID,IP:ip,Scope:"login",Status:200})
	AuditRevocations(verified.ID,revoked,"session_limit")
	Notify(revoked);return pair,nil
}

// Rotate serializes all account mutations in user -> session -> token order.
// Replay revocation must commit, so return ErrInvalid only after the transaction.
func Rotate(ctx context.Context, raw string)(Pair,error){
	hash,err:=refreshHash(raw);if err!=nil{return Pair{},err}
	if config.DB==nil{return Pair{},ErrUnavailable}
	var seed models.RefreshToken
	if err=db(ctx).First(&seed,"token_hash = ?",hash).Error;err!=nil{
		if errors.Is(err,gorm.ErrRecordNotFound){return Pair{},ErrInvalid};return Pair{},ErrUnavailable
	}
	var initial models.Session
	if err=db(ctx).First(&initial,"id = ?",seed.SessionID).Error;err!=nil{
		if errors.Is(err,gorm.ErrRecordNotFound){return Pair{},ErrInvalid};return Pair{},ErrUnavailable
	}
	var pair Pair
	var replay bool
	var revoked []string
	err=db(ctx).Transaction(func(tx *gorm.DB)error{
		u,err:=lockUser(tx,initial.UserID);if err!=nil{return err}
		var s models.Session
		if err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).First(&s,"id = ? AND user_id = ?",initial.ID,u.ID).Error;err!=nil{
			if errors.Is(err,gorm.ErrRecordNotFound){return ErrInvalid};return err}
		now:=time.Now().UTC()
		if !active(u)||s.RevokedAt!=nil||!now.Before(s.ExpiresAt){return ErrInvalid}
		var token models.RefreshToken
		if err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).First(&token,"id = ? AND session_id = ? AND token_hash = ?",seed.ID,s.ID,hash).Error;err!=nil{
			if errors.Is(err,gorm.ErrRecordNotFound){return ErrInvalid};return err}
		if !now.Before(token.ExpiresAt){return ErrInvalid}
		if token.UsedAt!=nil{
			replay=true;revoked,err=revokeRows(tx,u.ID,s.ID,"refresh_reuse");return err
		}
		result:=tx.Model(&models.RefreshToken{}).Where("id = ? AND used_at IS NULL",token.ID).Update("used_at",now)
		if result.Error!=nil{return result.Error};if result.RowsAffected!=1{return ErrInvalid}
		if err:=tx.Model(&models.Session{}).Where("id = ?",s.ID).Update("last_seen_at",now).Error;err!=nil{return err}
		pair,err=issue(tx,u,s);return err
	})
	if err!=nil{return Pair{},publicErr(err)}
	if replay{
		audit.Record(audit.RefreshReuse,audit.Fields{UserID:initial.UserID,SessionID:initial.ID,Scope:"refresh_reuse",Status:401})
		AuditRevocations(initial.UserID,revoked,"refresh_reuse")
	}
	Notify(revoked)
	if replay{return Pair{},ErrInvalid}
	return pair,nil
}

// Validate is reserved for sensitive operations and connection admission.
func Validate(ctx context.Context,userID,sid string)error{
	if !validID(userID)||!validID(sid){return ErrInvalid}
	if config.DB==nil{return ErrUnavailable}
	ctx,cancel:=context.WithTimeout(ctx,2*time.Second);defer cancel()
	var n int64
	err:=db(ctx).Table("sessions").Joins("JOIN users ON users.id = sessions.user_id").
		Where("sessions.id = ? AND sessions.user_id = ? AND sessions.revoked_at IS NULL AND sessions.expires_at > ? AND users.is_verified = ? AND users.status = ?",sid,userID,time.Now().UTC(),true,"active").Count(&n).Error
	if err!=nil{return ErrUnavailable};if n!=1{return ErrInvalid};return nil
}
func List(ctx context.Context,userID string)([]models.Session,error){
	if config.DB==nil{return nil,ErrUnavailable}
	rows:=[]models.Session{}
	err:=db(ctx).Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?",userID,time.Now().UTC()).Order("created_at DESC").Find(&rows).Error
	return rows,publicErr(err)
}
func Revoke(ctx context.Context,userID,authorSID,targetSID string)error{
	if config.DB==nil{return ErrUnavailable}
	if !validID(userID)||!validID(authorSID)||(targetSID!=""&&!validID(targetSID)){return ErrInvalid}
	var ids []string
	err:=db(ctx).Transaction(func(tx *gorm.DB)error{
		u,err:=lockUser(tx,userID);if err!=nil{return err};if !active(u){return ErrInvalid}
		var author models.Session
		if err:=tx.First(&author,"id = ? AND user_id = ? AND revoked_at IS NULL AND expires_at > ?",authorSID,userID,time.Now().UTC()).Error;err!=nil{
			if errors.Is(err,gorm.ErrRecordNotFound){return ErrInvalid};return err}
		ids,err=revokeRows(tx,userID,targetSID,"logout");return err
	})
	if err!=nil{return publicErr(err)};AuditRevocations(userID,ids,"logout");Notify(ids);return nil
}

// RunMaintenance is tied to application worker lifetime. Redis is advisory:
// if an event is lost, old access JWTs expire within five minutes.
func RunMaintenance(ctx context.Context){
	ticker:=time.NewTicker(time.Hour);defer ticker.Stop()
	sub:=config.RedisClient.Subscribe(ctx,RevocationChannel);defer sub.Close()
	ch:=sub.Channel()
	cleanup:=func(){
		if err:=db(ctx).Where("expires_at <= ?",time.Now().UTC()).Delete(&models.RefreshToken{}).Error;err!=nil{log.Print("refresh token cleanup failed");return}
		if err:=db(ctx).Where("expires_at <= ?",time.Now().UTC()).Delete(&models.Session{}).Error;err!=nil{log.Print("session cleanup failed")}
	}
	cleanup()
	for{select{
	case <-ctx.Done():return
	case msg,ok:=<-ch:if !ok{return};if validID(msg.Payload)&&config.Realtime!=nil{config.Realtime.RevokeSession(msg.Payload)}
	case <-ticker.C:cleanup()
	}}
}
