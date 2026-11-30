package utils

import (
	"errors"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const MaxImageBytes = 10 << 20
const MaxImageRequestBytes int64 = MaxImageBytes + (64 << 10)

var ErrImageTooLarge = errors.New("image_request_too_large")

func imageReadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return ErrImageTooLarge
	}
	return errors.New("An image file up to 10 MB is required")
}

// UploadImage is shared by avatars and product photos. Never trust a client
// filename/extension or store executable formats under the public upload root.
func UploadImage(c *gin.Context, field, category string) (string, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxImageRequestBytes)
	if c.Request.ContentLength > MaxImageRequestBytes {
		return "", ErrImageTooLarge
	}
	if err := c.Request.ParseMultipartForm(MaxImageBytes); err != nil {
		return "", imageReadError(err)
	}
	defer c.Request.MultipartForm.RemoveAll()
	// Multipart may stop at its final boundary. Count any trailing bytes before saving.
	if _, err := io.Copy(io.Discard, c.Request.Body); err != nil {
		return "", imageReadError(err)
	}
	file, _, err := c.Request.FormFile(field)
	if err != nil {
		return "", errors.New("An image file up to 10 MB is required")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxImageBytes+1))
	if len(data) > MaxImageBytes {
		return "", ErrImageTooLarge
	}
	if err != nil || len(data) == 0 {
		return "", errors.New("An image file up to 10 MB is required")
	}
	ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}[http.DetectContentType(data)]
	if ext == "" {
		return "", errors.New("Only JPEG, PNG or WebP images are supported")
	}
	directory := filepath.Join("uploads", category)
	if err := os.MkdirAll(directory, 0755); err != nil {
		log.Printf("Image storage: %v", err)
		return "", errors.New("Failed to save image")
	}
	path := filepath.Join(directory, uuid.NewString()+ext)
	if err := os.WriteFile(path, data, 0644); err != nil {
		os.Remove(path)
		log.Printf("Image storage: %v", err)
		return "", errors.New("Failed to save image")
	}
	return "/" + filepath.ToSlash(path), nil
}
