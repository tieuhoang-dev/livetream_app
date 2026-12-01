package services

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"livesteam_app/config"
	"livesteam_app/models"
)

func canonicalMediaID(id string)bool{
	u,err:=uuid.Parse(id)
	return err==nil&&u!=uuid.Nil&&u.String()==id
}

// Issuance locks user -> session -> live, in the same order as auth
// revocation (user -> session). The live lock serializes publisher takeover
// and end. Only SQL and local signing occur in the transaction.
func CreateLiveMediaSession(ctx context.Context,liveID,userID,sid string,publish bool)(LiveMediaSession,error){
	if !canonicalMediaID(userID)||!canonicalMediaID(sid){return LiveMediaSession{},errors.New("invalid_session")}
	id,err:=uuid.Parse(liveID)
	if err!=nil||id==uuid.Nil{return LiveMediaSession{},errors.New("livestream_not_found")}
	if config.DB==nil{return LiveMediaSession{},errors.New("live_media_unavailable")}
	var result LiveMediaSession
	db:=config.DB.WithContext(ctx).Session(&gorm.Session{Logger:logger.Default.LogMode(logger.Silent)})
	err=businessTransaction(db,func(tx *gorm.DB)error{
		result=LiveMediaSession{}
		var user models.User
		if err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).Select("id","status","is_verified").Take(&user,"id = ?",userID).Error;err!=nil{
			if errors.Is(err,gorm.ErrRecordNotFound){return errors.New("invalid_session")};return err
		}
		if !user.IsVerified||user.Status!="active"{return errors.New("invalid_session")}
		var auth models.Session
		if err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).Select("id","user_id","expires_at","revoked_at").Take(&auth,"id = ? AND user_id = ?",sid,userID).Error;err!=nil{
			if errors.Is(err,gorm.ErrRecordNotFound){return errors.New("invalid_session")};return err
		}
		if auth.RevokedAt!=nil||!auth.ExpiresAt.After(time.Now()){return errors.New("invalid_session")}
		var live models.Livestream
		if err:=tx.Clauses(clause.Locking{Strength:"UPDATE"}).Select("id","seller_id","status","media_publisher_binding_id","media_publisher_generation").Take(&live,"id = ?",id.String()).Error;err!=nil{return lookupError(err,"livestream_not_found")}
		if publish&&live.SellerID!=userID{return errors.New("forbidden")}
		if live.Status!="start"{return errors.New("livestream_not_active")}
		settings,err:=liveKitConfig()
		if err!=nil{return err}
		var binding models.LiveMediaBinding
		err=tx.Take(&binding,"livestream_id = ? AND session_id = ?",live.ID,sid).Error
		if errors.Is(err,gorm.ErrRecordNotFound){
			binding=models.LiveMediaBinding{ID:uuid.NewString(),LivestreamID:live.ID,SessionID:sid,UserID:userID}
			if err:=tx.Create(&binding).Error;err!=nil{return err}
		}else if err!=nil{return err}
		if binding.UserID!=userID||!canonicalMediaID(binding.ID){return errors.New("invalid_session")}
		identity:="viewer-"+binding.ID+"-"+uuid.NewString()
		grant:=jwt.MapClaims{"roomJoin":true,"room":liveKitRoom(live.ID),"canPublish":publish,"canSubscribe":!publish,"canPublishData":false,"canUpdateOwnMetadata":false}
		if publish{
			generation:=""
			if live.MediaPublisherBindingID!=nil&&*live.MediaPublisherBindingID==binding.ID&&live.MediaPublisherGeneration!=nil&&canonicalMediaID(*live.MediaPublisherGeneration){
				generation=*live.MediaPublisherGeneration
			}else{
				generation=uuid.NewString()
				if err:=tx.Model(&live).Updates(map[string]any{"media_publisher_binding_id":binding.ID,"media_publisher_generation":generation}).Error;err!=nil{return err}
			}
			identity="seller-"+generation
			grant["canPublishSources"]=[]string{"camera","microphone"}
		}
		expiry:=time.Now().Add(90*time.Second)
		if auth.ExpiresAt.Before(expiry){expiry=auth.ExpiresAt}
		token,err:=settings.signUntil(identity,grant,expiry)
		if err!=nil{return err}
		result=LiveMediaSession{URL:settings.url,Token:token}
		return nil
	})
	if err!=nil{return LiveMediaSession{},err}
	return result,nil
}

func viewerBindingID(identity string)string{
	if !strings.HasPrefix(identity,"viewer-")||len(identity)!=len("viewer-")+36+1+36{return ""}
	raw:=strings.TrimPrefix(identity,"viewer-")
	if raw[36]!='-'||!canonicalMediaID(raw[:36])||!canonicalMediaID(raw[37:]){return ""}
	return raw[:36]
}

// Re-read room state after ListParticipants, then check the durable bindings
// against current sessions/accounts with one bounded query. Do not treat a
// database error as authorization to remove otherwise unknown participants.
func inspectLiveMedia(ctx context.Context,liveID string)(bool,error){
	ctx,cancel:=context.WithTimeout(ctx,8*time.Second)
	defer cancel()
	participants,err:=listLiveParticipants(ctx,liveID)
	if err!=nil||len(participants)==0{return false,err}
	db:=config.DB.WithContext(ctx).Session(&gorm.Session{Logger:logger.Default.LogMode(logger.Silent)})
	var live models.Livestream
	if err:=db.Select("id","status","seller_id","media_publisher_binding_id","media_publisher_generation").Take(&live,"id = ?",liveID).Error;err!=nil{return false,err}
	if live.Status!="start"{return false,nil} // ended-room cleanup belongs to 4D-2
	ids:=make([]string,0,len(participants)+1)
	if live.MediaPublisherBindingID!=nil{ids=append(ids,*live.MediaPublisherBindingID)}
	for _,p:=range participants{if id:=viewerBindingID(p.Identity);id!=""{ids=append(ids,id)}}
	valid:=map[string]string{}
	if len(ids)>0{
		var rows []models.LiveMediaBinding
		if err:=db.Model(&models.LiveMediaBinding{}).
			Select("live_media_bindings.id","live_media_bindings.user_id").
			Joins("JOIN sessions ON sessions.id = live_media_bindings.session_id AND sessions.user_id = live_media_bindings.user_id").
			Joins("JOIN users ON users.id = live_media_bindings.user_id").
			Where("live_media_bindings.livestream_id = ? AND live_media_bindings.id IN ? AND sessions.revoked_at IS NULL AND sessions.expires_at > ? AND users.is_verified = ? AND users.status = ?",liveID,ids,time.Now(),true,"active").
			Find(&rows).Error;err!=nil{return false,err}
		for _,row:=range rows{valid[row.ID]=row.UserID}
	}
	publisher:=""
	if live.MediaPublisherBindingID!=nil&&live.MediaPublisherGeneration!=nil&&canonicalMediaID(*live.MediaPublisherGeneration)&&valid[*live.MediaPublisherBindingID]==live.SellerID&&live.SellerID!=""{
		publisher="seller-"+*live.MediaPublisherGeneration
	}
	present:=false
	var invalidPublishers,invalidOthers []string
	for _,p:=range participants{
		switch{
		case publisher!=""&&p.Identity==publisher:
			present=present||participantHasMedia(p)
		case viewerBindingID(p.Identity)!=""&&valid[viewerBindingID(p.Identity)]!="":
			// A viewer never counts as publisher presence.
		case strings.HasPrefix(p.Identity,"seller-"):
			invalidPublishers=append(invalidPublishers,p.Identity)
		default:
			invalidOthers=append(invalidOthers,p.Identity)
		}
	}
	// Prioritize invalid publishers; bound control calls per pass. A removed
	// self-hosted participant can replay a cached token, so every scan checks
	// again. No permanent blacklist or one-shot success assumption.
	var failure error
	for i,identity:=range append(invalidPublishers,invalidOthers...){
		if i>=16||ctx.Err()!=nil{failure=errors.New("media participant cleanup incomplete");break}
		if err:=removeLiveParticipant(ctx,liveID,identity);err!=nil{failure=errors.New("media participant cleanup incomplete")}
	}
	return present,failure
}
