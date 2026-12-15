package mailer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

var (
	brevoAPIURL = "https://api.brevo.com/v3/smtp/email"
	httpClient  = &http.Client{Timeout: 10 * time.Second}
)

func SendVerificationEmail(to string, code string) error {

	apiKey := strings.TrimSpace(os.Getenv("BREVO_API_KEY"))
	from := strings.TrimSpace(os.Getenv("FROM_EMAIL"))
	if apiKey == "" || from == "" {
		return fmt.Errorf("email provider is not configured")
	}

	url := brevoAPIURL

	body := map[string]interface{}{
		"sender": map[string]string{
			"email": from,
			"name":  "Your App",
		},
		"to": []map[string]string{
			{"email": to},
		},
		"subject": "Verify your account",
		"htmlContent": fmt.Sprintf(`
			<h2>Email Verification</h2>
			<p>Your verification code is:</p>
			<h1>%s</h1>
			<p>This code expires in 15 minutes.</p>
		`, code),
	}

	jsonData, err := json.Marshal(body)
	if err != nil {
		return err
	}

	req, err := http.NewRequest("POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return err
	}
	req.Header.Set("accept", "application/json")
	req.Header.Set("api-key", apiKey)
	req.Header.Set("content-type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// ĐOẠN CODE SỬA LỖI: Bắt buộc kiểm tra Status Code của HTTP
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Đọc thông báo lỗi chi tiết từ Brevo
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		errMessage := fmt.Errorf("Lỗi API Brevo (Status %d): %s", resp.StatusCode, string(bodyBytes))
		fmt.Println("❌ Bị lỗi:", errMessage)
		return errMessage
	}

	fmt.Println("✅ Email sent to:", to)
	return nil
}
