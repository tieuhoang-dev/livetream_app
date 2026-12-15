package mailer

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSendVerificationEmailContract(t *testing.T) {
	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != http.MethodPost || r.URL.Path != "/v3/smtp/email" {
				t.Errorf("unexpected Brevo request: %s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("api-key") != "xkeysib-fixture-key" {
				t.Errorf("unexpected api-key header: %q", r.Header.Get("api-key"))
			}
			if r.Header.Get("accept") != "application/json" || r.Header.Get("content-type") != "application/json" {
				t.Errorf("unexpected content headers: accept=%q content-type=%q", r.Header.Get("accept"), r.Header.Get("content-type"))
			}
			var payload struct {
				Sender struct {
					Email string `json:"email"`
					Name  string `json:"name"`
				} `json:"sender"`
				To []struct {
					Email string `json:"email"`
				} `json:"to"`
				Subject     string `json:"subject"`
				HTMLContent string `json:"htmlContent"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode Brevo payload: %v", err)
			}
			if payload.Sender.Email != "noreply@livemart.example" || len(payload.To) != 1 || payload.To[0].Email != "buyer@example.com" {
				t.Fatalf("wrong sender/recipient payload: %+v", payload)
			}
			if !strings.Contains(payload.HTMLContent, "482910") {
				t.Fatalf("OTP missing from HTML content: %s", payload.HTMLContent)
			}
			w.WriteHeader(status)
			w.Write([]byte(`{"messageId":"<20261215.1@smtp-relay.mailin.fr>"}`))
		}))
		defer server.Close()

		oldURL, oldClient := brevoAPIURL, httpClient
		brevoAPIURL = server.URL + "/v3/smtp/email"
		httpClient = server.Client()
		t.Cleanup(func() {
			brevoAPIURL, httpClient = oldURL, oldClient
		})

		// Leading/trailing whitespace in .env must not break Brevo authentication or sender address validation.
		t.Setenv("BREVO_API_KEY", "  xkeysib-fixture-key \r\n")
		t.Setenv("FROM_EMAIL", " noreply@livemart.example \r")
		if err := SendVerificationEmail("buyer@example.com", "482910"); err != nil {
			t.Fatalf("Brevo HTTP %d should succeed, got %v", status, err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 Brevo request, got %d", calls.Load())
		}
	}
}

func TestSendVerificationEmailGuardsAndUpstreamErrors(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"code":"unauthorized","message":"Key not found"}`))
	}))
	defer server.Close()

	oldURL, oldClient := brevoAPIURL, httpClient
	brevoAPIURL = server.URL + "/v3/smtp/email"
	httpClient = server.Client()
	t.Cleanup(func() {
		brevoAPIURL, httpClient = oldURL, oldClient
	})

	t.Setenv("BREVO_API_KEY", "   ")
	t.Setenv("FROM_EMAIL", "noreply@livemart.example")
	if err := SendVerificationEmail("buyer@example.com", "123456"); err == nil || calls.Load() != 0 {
		t.Fatalf("unconfigured Brevo must fail before network call, err=%v calls=%d", err, calls.Load())
	}

	t.Setenv("BREVO_API_KEY", "invalid-key")
	t.Setenv("FROM_EMAIL", "   ")
	if err := SendVerificationEmail("buyer@example.com", "123456"); err == nil || calls.Load() != 0 {
		t.Fatalf("missing FROM_EMAIL must fail before network call, err=%v calls=%d", err, calls.Load())
	}

	t.Setenv("BREVO_API_KEY", "invalid-key")
	t.Setenv("FROM_EMAIL", "noreply@livemart.example")
	err := SendVerificationEmail("buyer@example.com", "123456")
	if err == nil || !strings.Contains(err.Error(), "401") || calls.Load() != 1 {
		t.Fatalf("expected 401 Brevo error, got err=%v calls=%d", err, calls.Load())
	}
}
