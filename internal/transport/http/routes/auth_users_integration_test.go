package routes_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"livesteam_app/internal/models"
)

func TestConnectedAuthAndUsers(t *testing.T) {
	h := newAPIHarness(t)
	db, buyer, tokens, server, client, password := h.db, h.buyer, h.tokens, h.server, h.client, h.password
	call := h.call

	t.Run("protected routes require JWT", func(t *testing.T) {
		for _, endpoint := range [][2]string{
			{"POST", "/api/products"}, {"PATCH", "/api/products/" + uuid.NewString()},
			{"DELETE", "/api/products/" + uuid.NewString()}, {"POST", "/api/products/" + uuid.NewString() + "/stock"},
			{"PUT", "/api/users/me"}, {"POST", "/api/users/me/avatar"}, {"POST", "/api/orders"},
			{"GET", "/api/orders"}, {"GET", "/api/orders/" + uuid.NewString()},
			{"GET", "/api/sales/offline"}, {"GET", "/api/sales/offline/" + uuid.NewString()},
			{"GET", "/api/sales/orders"}, {"GET", "/api/sales/orders/" + uuid.NewString()},
			{"POST", "/api/sales/orders/" + uuid.NewString() + "/pay"},
			{"POST", "/api/sales/orders/" + uuid.NewString() + "/refund"},
			{"POST", "/api/orders/" + uuid.NewString() + "/pay"}, {"POST", "/api/orders/" + uuid.NewString() + "/cancel"},
			{"POST", "/api/orders/" + uuid.NewString() + "/refund"},
			{"POST", "/api/livestreams/" + uuid.NewString() + "/products"},
			{"DELETE", "/api/livestreams/" + uuid.NewString() + "/products/" + uuid.NewString()},
		} {
			call(t, "", endpoint[0], endpoint[1], nil, 401)
		}
	})

	t.Run("profile and downloadable avatar", func(t *testing.T) {
		call(t, buyer.ID, "PUT", "/api/users/me", gin.H{"fullname": "Buyer Test", "avatar": "/test.png"}, 200)
		var updated models.User
		db.First(&updated, "id = ?", buyer.ID)
		if updated.Fullname != "Buyer Test" {
			t.Fatal("profile did not use the UUID from JWT")
		}
		image, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j1ioAAAAASUVORK5CYII=")
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, _ := form.CreateFormFile("file", "avatar.png")
		part.Write(image)
		form.Close()
		req, _ := http.NewRequest("POST", server.URL+"/api/users/me/avatar", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+tokens[buyer.ID])
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]string
		json.NewDecoder(res.Body).Decode(&out)
		if res.StatusCode != 200 || !strings.HasPrefix(out["url"], "/uploads/") {
			t.Fatalf("avatar response: %d %v", res.StatusCode, out)
		}
		download, err := client.Get(server.URL + out["url"])
		if err != nil {
			t.Fatal(err)
		}
		defer download.Body.Close()
		data, _ := io.ReadAll(download.Body)
		if download.StatusCode != 200 || !bytes.Equal(data, image) {
			t.Fatal("uploaded avatar cannot be downloaded")
		}
		db.First(&updated, "id = ?", buyer.ID)
		if updated.Avatar != out["url"] {
			t.Fatal("avatar URL not persisted for authenticated user")
		}
	})

	t.Run("password reset uses a separate expiring single-use OTP", func(t *testing.T) {
		call(t, "", "POST", "/api/users/password/reset-request", gin.H{"email": "missing-" + uuid.NewString() + "@example.invalid"}, 404)
		call(t, "", "POST", "/api/users/password/reset-request", gin.H{"email": buyer.Email}, 502)
		var before models.User
		db.First(&before, "id = ?", buyer.ID)
		if before.PasswordResetCodeHash == "" || before.PasswordResetExpiresAt == nil {
			t.Fatal("reset request did not save an expiring hashed OTP")
		}
		otpHash, _ := bcrypt.GenerateFromPassword([]byte("123456"), bcrypt.MinCost)
		db.Model(&models.User{}).Where("id = ?", buyer.ID).Updates(map[string]interface{}{"password_reset_code_hash": string(otpHash), "password_reset_expires_at": time.Now().Add(-time.Minute)})
		payload := gin.H{"email": buyer.Email, "code": "123456", "new_password": "New-local-test-password"}
		call(t, "", "POST", "/api/users/password/reset", payload, 400)
		db.Model(&models.User{}).Where("id = ?", buyer.ID).Update("password_reset_expires_at", time.Now().Add(time.Minute))
		call(t, "", "POST", "/api/users/password/reset", gin.H{"email": buyer.Email, "code": "000000", "new_password": "New-local-test-password"}, 400)
		call(t, "", "POST", "/api/users/verify", gin.H{"email": buyer.Email, "code": "123456"}, 400)
		call(t, "", "POST", "/api/users/password/reset", payload, 200)
		call(t, "", "POST", "/api/users/password/reset", payload, 400)
		call(t, "", "POST", "/api/users/login", gin.H{"email": buyer.Email, "password": password}, 400)
		call(t, "", "POST", "/api/users/login", gin.H{"email": buyer.Email, "password": "New-local-test-password"}, 200)
	})
}
