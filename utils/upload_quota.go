package utils

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"livesteam_app/config"
	"livesteam_app/models"
)

var (
	ErrUploadQuota = errors.New("upload_user_quota_exhausted")
	ErrUploadGlobalQuota = errors.New("upload_storage_full")
	ErrUploadUnavailable = errors.New("upload_unavailable")
	ErrUploadForbidden = errors.New("upload_forbidden")
	ErrUploadBusy = errors.New("upload_busy")
)

type uploadLimits struct {
	userBytes, userFiles, globalBytes, globalFiles int64
}

var defaultUploadLimits = uploadLimits{100 << 20, 200, 2 << 30, 10000}

func uploadDB(ctx context.Context) *gorm.DB {
	return config.DB.WithContext(ctx).Session(&gorm.Session{Logger:logger.Default.LogMode(logger.Silent)})
}

func lockUploadQuota(tx *gorm.DB) error {
	row:=models.UploadQuotaLock{ID:"global"}
	if err:=tx.Clauses(clause.OnConflict{DoNothing:true}).Create(&row).Error;err!=nil{return err}
	return tx.Clauses(clause.Locking{Strength:"UPDATE"}).First(&row,"id = ?",row.ID).Error
}

type uploadUsage struct {
	Bytes int64
	Files int64
}
func readUploadUsage(tx *gorm.DB,userID string)(uploadUsage,error){
	var usage uploadUsage
	q:=tx.Model(&models.UploadAllocation{})
	if userID!=""{q=q.Where("user_id = ?",userID)}
	err:=q.Select("COALESCE(SUM(bytes),0) AS bytes, COUNT(*) AS files").Scan(&usage).Error
	return usage,err
}

func reserveUpload(ctx context.Context, row models.UploadAllocation, limits uploadLimits) error {
	id,err:=uuid.Parse(row.UserID)
	if err!=nil||id==uuid.Nil||id.String()!=row.UserID{return ErrUploadForbidden}
	if config.DB==nil||row.Bytes<=0{return ErrUploadUnavailable}
	err=uploadDB(ctx).Transaction(func(tx *gorm.DB)error{
		if err:=lockUploadQuota(tx);err!=nil{return err}
		var n int64
		if err:=tx.Model(&models.User{}).Where("id = ? AND is_verified = ? AND status = ?",row.UserID,true,"active").Count(&n).Error;err!=nil{return err}
		if n!=1{return ErrUploadForbidden}
		user,err:=readUploadUsage(tx,row.UserID);if err!=nil{return err}
		if user.Files>=limits.userFiles||row.Bytes>limits.userBytes-user.Bytes{return ErrUploadQuota}
		global,err:=readUploadUsage(tx,"");if err!=nil{return err}
		if global.Files>=limits.globalFiles||row.Bytes>limits.globalBytes-global.Bytes{return ErrUploadGlobalQuota}
		return tx.Create(&row).Error
	})
	if err==nil||errors.Is(err,ErrUploadQuota)||errors.Is(err,ErrUploadGlobalQuota)||errors.Is(err,ErrUploadForbidden){return err}
	return ErrUploadUnavailable
}

// Only call after a failed write when no public/staged file remains. If
// cleanup fails or the process crashes, retain the reservation conservatively.
func releaseUpload(ctx context.Context,id string)error{
	if config.DB==nil{return ErrUploadUnavailable}
	return uploadDB(ctx).Transaction(func(tx *gorm.DB)error{
		if err:=lockUploadQuota(tx);err!=nil{return err}
		return tx.Delete(&models.UploadAllocation{},"id = ?",id).Error
	})
}
