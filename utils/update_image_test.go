package utils

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestUploadImageBodyLimit(t *testing.T) {
	t.Chdir(t.TempDir())
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	for _, tc := range []struct {
		name string
		fileSize, trailing int
		wantTooLarge bool
	}{
		{"valid image", len(png), 0, false},
		{"file too large", MaxImageBytes+1, 0, true},
		{"oversize multipart trailing data", len(png), int(MaxImageRequestBytes), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			part, err := writer.CreateFormFile("file", "image.png")
			if err != nil { t.Fatal(err) }
			data := make([]byte, tc.fileSize)
			copy(data, png)
			if _, err := part.Write(data); err != nil { t.Fatal(err) }
			if err := writer.Close(); err != nil { t.Fatal(err) }
			body.Write(make([]byte, tc.trailing))
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/", &body)
			ctx.Request.Header.Set("Content-Type", writer.FormDataContentType())
			ctx.Request.ContentLength = -1
			ctx.Request.TransferEncoding = []string{"chunked"}
			url, err := UploadImage(ctx, "file", tc.name)
			if tc.wantTooLarge {
				if !errors.Is(err, ErrImageTooLarge) || url != "" {
					t.Fatalf("expected 413 error, got %q %v", url, err)
				}
				if _, err := os.Stat("uploads/"+tc.name); !os.IsNotExist(err) {
					t.Fatalf("oversized upload wrote files: %v", err)
				}
			} else if err != nil || url == "" {
				t.Fatalf("valid upload rejected: %q %v", url, err)
			}
		})
	}
}
