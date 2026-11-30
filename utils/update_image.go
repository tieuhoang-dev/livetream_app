package utils

import (
	"livesteam_app/internal/audit"
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"livesteam_app/models"
)

const MaxImageBytes = 10 << 20
const MaxImageRequestBytes int64 = MaxImageBytes + (64 << 10)
const MaxImageDimension = 4096
const MaxImagePixels = 8_000_000

var ErrImageTooLarge = errors.New("image_request_too_large")
var ErrInvalidImage = errors.New("invalid_image")
var imageSlots = make(chan struct{},2)

func imageReadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return ErrImageTooLarge
	}
	return ErrInvalidImage
}

type boundedImageBuffer struct { bytes.Buffer }
func (b *boundedImageBuffer) Write(p []byte)(int,error){
	if len(p)>MaxImageBytes-b.Len(){return 0,ErrImageTooLarge}
	return b.Buffer.Write(p)
}

// DecodeConfig before Decode bounds allocations. Re-encoding removes appended
// content, metadata and original filename. Only stdlib JPEG/PNG are accepted.
func normalizeImage(data []byte)([]byte,string,error){
	mime:=http.DetectContentType(data)
	if mime!="image/jpeg"&&mime!="image/png"{return nil,"",ErrInvalidImage}
	cfg,format,err:=image.DecodeConfig(bytes.NewReader(data))
	if err!=nil{return nil,"",ErrInvalidImage}
	if cfg.Width<1||cfg.Height<1||cfg.Width>MaxImageDimension||cfg.Height>MaxImageDimension||int64(cfg.Width)*int64(cfg.Height)>MaxImagePixels{return nil,"",ErrImageTooLarge}
	if (format!="png"&&format!="jpeg")||(format=="png"&&mime!="image/png")||(format=="jpeg"&&mime!="image/jpeg"){return nil,"",ErrInvalidImage}
	img,decoded,err:=image.Decode(bytes.NewReader(data))
	if err!=nil||decoded!=format||img.Bounds().Dx()!=cfg.Width||img.Bounds().Dy()!=cfg.Height{return nil,"",ErrInvalidImage}
	var output boundedImageBuffer
	ext:=".png"
	if format=="jpeg"{ext=".jpg";err=jpeg.Encode(&output,img,&jpeg.Options{Quality:85})}else{err=png.Encode(&output,img)}
	if err!=nil{if errors.Is(err,ErrImageTooLarge){return nil,"",ErrImageTooLarge};return nil,"",ErrInvalidImage}
	return output.Bytes(),ext,nil
}

func readImage(c *gin.Context,field string)([]byte,string,error){
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxImageRequestBytes)
	if c.Request.ContentLength > MaxImageRequestBytes {
		return nil,"",ErrImageTooLarge
	}
	if err:=c.Request.ParseMultipartForm(MaxImageBytes);err!=nil{return nil,"",imageReadError(err)}
	defer c.Request.MultipartForm.RemoveAll()
	if _,err:=io.Copy(io.Discard,c.Request.Body);err!=nil{return nil,"",imageReadError(err)}
	files:=c.Request.MultipartForm.File
	if len(files)!=1||len(files[field])!=1{return nil,"",ErrInvalidImage}
	file,_,err:=c.Request.FormFile(field);if err!=nil{return nil,"",ErrInvalidImage}
	defer file.Close()
	data,err:=io.ReadAll(io.LimitReader(file,MaxImageBytes+1))
	if len(data)>MaxImageBytes{return nil,"",ErrImageTooLarge}
	if err!=nil||len(data)==0{return nil,"",ErrInvalidImage}
	return normalizeImage(data)
}

// Store only complete normalized bytes. On error report whether cleanup
// succeeded; an uncertain write must retain its SQL quota reservation.
func writeImage(path string,data []byte)(clean bool,err error){
	if _,err:=os.Lstat(path);!os.IsNotExist(err){return false,ErrUploadUnavailable}
	f,err:=os.CreateTemp(filepath.Dir(path),".upload-*")
	if err!=nil{return true,ErrUploadUnavailable}
	tmp:=f.Name()
	defer func(){
		if err!=nil{
			f.Close()
			removeErr:=os.Remove(tmp)
			clean=removeErr==nil||os.IsNotExist(removeErr)
		}
	}()
	if _,err=f.Write(data);err!=nil{return false,err}
	if err=f.Chmod(0644);err!=nil{return false,err}
	if err=f.Close();err!=nil{return false,err}
	if err=os.Rename(tmp,path);err!=nil{return false,err}
	return false,nil
}

func UploadImage(c *gin.Context,field,category,userID string)(urlResult string,resultErr error){
	defer func(){if resultErr!=nil{
		scope:="product";if category=="avatars"{scope="avatar"}
		audit.Record(audit.UploadRejected,audit.Fields{UserID:userID,IP:c.ClientIP(),Scope:scope,Status:UploadErrorStatus(resultErr)})
		c.Set("middlewares.securityAuditRecorded",true)
	}}()
	if category!="avatars"&&category!="products"{return "",ErrInvalidImage}
	// Bound multipart parsing and decoding concurrency per process.
	select{case imageSlots<-struct{}{}:defer func(){<-imageSlots}();default:return "",ErrUploadBusy}
	data,ext,err:=readImage(c,field);if err!=nil{return "",err}
	directory:=filepath.Join("uploads",category)
	if err=os.MkdirAll(directory,0755);err!=nil{return "",ErrUploadUnavailable}
	id:=uuid.NewString()
	path:=filepath.Join(directory,id+ext)
	url:="/"+filepath.ToSlash(path)
	row:=models.UploadAllocation{ID:id,UserID:userID,Path:url,Bytes:int64(len(data))}
	if err=reserveUpload(c.Request.Context(),row,defaultUploadLimits);err!=nil{return "",err}
	clean,err:=writeImage(path,data)
	if err!=nil{
		if clean{
			ctx,cancel:=context.WithTimeout(context.Background(),3*time.Second)
			_ = releaseUpload(ctx,id)
			cancel()
		}
		return "",ErrUploadUnavailable
	}
	return url,nil
}

func UploadErrorStatus(err error) int {
	switch {
	case errors.Is(err,ErrImageTooLarge):return http.StatusRequestEntityTooLarge
	case errors.Is(err,ErrUploadQuota):return http.StatusTooManyRequests
	case errors.Is(err,ErrUploadGlobalQuota):return http.StatusInsufficientStorage
	case errors.Is(err,ErrUploadUnavailable),errors.Is(err,ErrUploadBusy):return http.StatusServiceUnavailable
	case errors.Is(err,ErrUploadForbidden):return http.StatusForbidden
	default:return http.StatusBadRequest
	}
}
