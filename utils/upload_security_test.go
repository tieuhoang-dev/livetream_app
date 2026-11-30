package utils

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"livesteam_app/config"
	"livesteam_app/models"
)

func TestImageNormalization(t *testing.T){
	img:=image.NewRGBA(image.Rect(0,0,2,2))
	img.Set(0,0,color.RGBA{R:240,A:255})
	var pngBytes,jpegBytes bytes.Buffer
	if err:=png.Encode(&pngBytes,img);err!=nil{t.Fatal(err)}
	if err:=jpeg.Encode(&jpegBytes,img,nil);err!=nil{t.Fatal(err)}
	for _,tc:=range []struct{data []byte;ext string}{
		{pngBytes.Bytes(),".png"},{jpegBytes.Bytes(),".jpg"},
	}{
		input:=append(append([]byte(nil),tc.data...),[]byte("SECRET-TRAILING-CONTENT")...)
		out,ext,err:=normalizeImage(input)
		if err!=nil||ext!=tc.ext||bytes.Contains(out,[]byte("SECRET-TRAILING-CONTENT")){t.Fatal("normalization failed",err,ext)}
		decoded,_,err:=image.Decode(bytes.NewReader(out));if err!=nil||decoded.Bounds()!=img.Bounds(){t.Fatal("output is not a valid image",err)}
	}
	for _,bad:=range [][]byte{nil,[]byte("<svg/>"),pngBytes.Bytes()[:8],jpegBytes.Bytes()[:10]}{
		if _,_,err:=normalizeImage(bad);!errors.Is(err,ErrInvalidImage){t.Fatal("forged image accepted",err)}
	}
	var wide bytes.Buffer
	if err:=png.Encode(&wide,image.NewGray(image.Rect(0,0,MaxImageDimension+1,1)));err!=nil{t.Fatal(err)}
	if _,_,err:=normalizeImage(wide.Bytes());!errors.Is(err,ErrImageTooLarge){t.Fatal("oversized dimensions accepted",err)}
	var pixels bytes.Buffer
	if err:=png.Encode(&pixels,image.NewGray(image.Rect(0,0,3000,3000)));err!=nil{t.Fatal(err)}
	if _,_,err:=normalizeImage(pixels.Bytes());!errors.Is(err,ErrImageTooLarge){t.Fatal("pixel limit bypassed",err)}
}

func TestWriteImage(t *testing.T){
	dir:=t.TempDir();path:=filepath.Join(dir,"photo.png")
	if _,err:=writeImage(path,[]byte("fixture"));err!=nil{t.Fatal(err)}
	b,err:=os.ReadFile(path);if err!=nil||string(b)!="fixture"{t.Fatal("file not saved",err)}
	if _,err=writeImage(path,[]byte("overwrite"));err==nil{t.Fatal("existing file overwritten")}
	b,_=os.ReadFile(path);if string(b)!="fixture"{t.Fatal("existing file changed")}
	entries,err:=os.ReadDir(dir);if err!=nil||len(entries)!=1{t.Fatal("temporary file leaked",err)}
}

func TestUploadQuotaMySQL(t *testing.T){
	dsn:=os.Getenv("TEST_MYSQL_DSN");if dsn==""{t.Skip("set TEST_MYSQL_DSN")}
	db,err:=gorm.Open(mysql.Open(dsn),&gorm.Config{DisableForeignKeyConstraintWhenMigrating:true,Logger:logger.Default.LogMode(logger.Silent)})
	if err!=nil{t.Fatal(err)}
	sqlDB,err:=db.DB();if err!=nil{t.Fatal(err)};defer sqlDB.Close()
	if err=models.MigrateAll(db);err!=nil{t.Fatal(err)}
	old:=config.DB;config.DB=db;defer func(){config.DB=old}()
	ctx:=context.Background()
	newUser:=func()string{
		id:=uuid.NewString()
		u:=models.User{ID:id,Username:id,Email:id+"@example.invalid",PasswordHash:"fixture",Role:"user",Status:"active",IsVerified:true}
		if err:=db.Create(&u).Error;err!=nil{t.Fatal(err)}
		return id
	}
	a,b:=newUser(),newUser()
	defer func(){db.Where("user_id IN ?",[]string{a,b}).Delete(&models.UploadAllocation{});db.Where("id IN ?",[]string{a,b}).Delete(&models.User{})}()
	row:=func(user string,n int64)models.UploadAllocation{
		id:=uuid.NewString();return models.UploadAllocation{ID:id,UserID:user,Path:"/uploads/products/"+id+".png",Bytes:n}
	}
	baseline,err:=readUploadUsage(db,"");if err!=nil{t.Fatal(err)}
	limits:=uploadLimits{100,3,baseline.Bytes+130,baseline.Files+10}
	var ok,denied,unexpected atomic.Int32
	var wg sync.WaitGroup
	for i:=0;i<12;i++{wg.Add(1);go func(){defer wg.Done();e:=reserveUpload(ctx,row(a,40),limits);switch{case e==nil:ok.Add(1);case errors.Is(e,ErrUploadQuota):denied.Add(1);default:unexpected.Add(1)}}()}
	wg.Wait()
	if ok.Load()!=2||denied.Load()!=10||unexpected.Load()!=0{t.Fatalf("quota outcomes %d %d %d",ok.Load(),denied.Load(),unexpected.Load())}
	other:=row(b,50)
	if err:=reserveUpload(ctx,other,limits);err!=nil{t.Fatal(err)}
	if err:=reserveUpload(ctx,row(b,1),limits);!errors.Is(err,ErrUploadGlobalQuota){t.Fatal("global quota bypassed",err)}
	if err:=releaseUpload(ctx,other.ID);err!=nil{t.Fatal(err)}
	if err:=reserveUpload(ctx,row(a,1),limits);err!=nil{t.Fatal(err)}
	if err:=reserveUpload(ctx,row(a,1),limits);!errors.Is(err,ErrUploadQuota){t.Fatal("file count quota bypassed",err)}
	if err:=reserveUpload(ctx,row(uuid.NewString(),1),limits);!errors.Is(err,ErrUploadForbidden){t.Fatal("unknown user accepted",err)}
}
