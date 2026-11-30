package utils

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/http/httptest"
	"image"
	"image/png"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestUploadImageBodyLimit(t *testing.T) {
	t.Chdir(t.TempDir())
	var encoded bytes.Buffer
	if err:=png.Encode(&encoded,image.NewRGBA(image.Rect(0,0,1,1)));err!=nil{t.Fatal(err)}
	pngData:=encoded.Bytes()
	for _, tc := range []struct {
		name string
		fileSize, trailing int
		wantTooLarge bool
	}{
		{"valid image", len(pngData), 0, false},
		{"file too large", MaxImageBytes+1, 0, true},
		{"oversize multipart trailing data", len(pngData), int(MaxImageRequestBytes), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			part, err := writer.CreateFormFile("file", "image.png")
			if err != nil { t.Fatal(err) }
			data := make([]byte, tc.fileSize)
			copy(data, pngData)
			if _, err := part.Write(data); err != nil { t.Fatal(err) }
			if err := writer.Close(); err != nil { t.Fatal(err) }
			body.Write(make([]byte, tc.trailing))
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/", &body)
			ctx.Request.Header.Set("Content-Type", writer.FormDataContentType())
			ctx.Request.ContentLength = -1
			ctx.Request.TransferEncoding = []string{"chunked"}
			normalized, _, err := readImage(ctx, "file")
			if tc.wantTooLarge {
				if !errors.Is(err, ErrImageTooLarge) || len(normalized) != 0 {
					t.Fatalf("expected 413 error, got %q %v", normalized, err)
				}
			} else if err != nil || len(normalized) == 0 {
				t.Fatalf("valid upload rejected: %q %v", normalized, err)
			}
		})
	}
}

func TestUploadAdmissionAndMultipart(t *testing.T){
	t.Chdir(t.TempDir())
	var encoded bytes.Buffer
	if err:=png.Encode(&encoded,image.NewRGBA(image.Rect(0,0,1,1)));err!=nil{t.Fatal(err)}
	var body bytes.Buffer
	writer:=multipart.NewWriter(&body)
	for i:=0;i<2;i++{
		part,err:=writer.CreateFormFile("file","image.png");if err!=nil{t.Fatal(err)}
		if _,err=part.Write(encoded.Bytes());err!=nil{t.Fatal(err)}
	}
	if err:=writer.Close();err!=nil{t.Fatal(err)}
	ctx,_:=gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request=httptest.NewRequest("POST","/",&body)
	ctx.Request.Header.Set("Content-Type",writer.FormDataContentType())
	if _,_,err:=readImage(ctx,"file");!errors.Is(err,ErrInvalidImage){t.Fatal("multiple files accepted",err)}
	for i:=0;i<cap(imageSlots);i++{imageSlots<-struct{}{}}
	defer func(){for i:=0;i<cap(imageSlots);i++{<-imageSlots}}()
	if _,err:=UploadImage(ctx,"file","products","unused");!errors.Is(err,ErrUploadBusy){t.Fatal("decode admission unbounded",err)}
}
