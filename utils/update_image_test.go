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
