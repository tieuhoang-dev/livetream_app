// Package livekit provides JWT signing and Twirp RoomService calls for LiveKit Cloud.
package livekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type Settings struct {
	URL    string
	APIURL string
	Key    string
	Secret string
}

func LoadConfig() (Settings, error) {
	s := Settings{
		URL:    strings.TrimRight(strings.TrimSpace(os.Getenv("LIVEKIT_URL")), "/"),
		APIURL: strings.TrimRight(strings.TrimSpace(os.Getenv("LIVEKIT_API_URL")), "/"),
		Key:    strings.TrimSpace(os.Getenv("LIVEKIT_API_KEY")),
		Secret: strings.TrimSpace(os.Getenv("LIVEKIT_API_SECRET")),
	}
	if !validOrigin(s.URL, "ws", "wss") || s.Key == "" || s.Secret == "" {
		return Settings{}, errors.New("live_media_unavailable")
	}
	if parsed, err := url.Parse(s.URL); err == nil {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		s.URL = parsed.String()
		if s.APIURL == "" {
			s.APIURL = "http" + strings.TrimPrefix(s.URL, "ws")
		}
	}
	if !validOrigin(s.APIURL, "http", "https") {
		return Settings{}, errors.New("live_media_unavailable")
	}
	if parsed, err := url.Parse(s.APIURL); err == nil {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		s.APIURL = parsed.String()
	}
	return s, nil
}

func IsUnconfigured() bool {
	return strings.TrimSpace(os.Getenv("LIVEKIT_URL")) == "" &&
		strings.TrimSpace(os.Getenv("LIVEKIT_API_KEY")) == "" &&
		strings.TrimSpace(os.Getenv("LIVEKIT_API_SECRET")) == "" &&
		strings.TrimSpace(os.Getenv("LIVEKIT_API_URL")) == ""
}

func validOrigin(value, plainScheme, secureScheme string) bool {
	origin, err := url.Parse(value)
	return err == nil && (origin.Scheme == plainScheme || origin.Scheme == secureScheme) &&
		origin.Hostname() != "" && origin.User == nil && origin.Path == "" &&
		origin.RawQuery == "" && !origin.ForceQuery && origin.Fragment == ""
}

func RoomName(liveID string) string { return "livemart-" + liveID }

func (s Settings) Sign(identity string, grant jwt.MapClaims) (string, error) {
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": s.Key, "nbf": now.Unix(), "exp": now.Add(90 * time.Second).Unix(), "video": grant,
	}
	if identity != "" {
		claims["sub"] = identity
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.Secret))
}

var httpClient = &http.Client{
	Timeout:       4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func callRoomService(ctx context.Context, method string, grant jwt.MapClaims, reqBody any, respBody any) (int, error) {
	settings, err := LoadConfig()
	if err != nil {
		return 0, err
	}
	token, err := settings.Sign("", grant)
	if err != nil {
		return 0, err
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, settings.APIURL+"/twirp/livekit.RoomService/"+method, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK && respBody != nil {
		if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(respBody); err != nil {
			return response.StatusCode, err
		}
	}
	return response.StatusCode, nil
}

func DeleteRoom(liveID string) error {
	if IsUnconfigured() {
		return nil
	}
	status, err := callRoomService(
		context.Background(),
		"DeleteRoom",
		jwt.MapClaims{"roomCreate": true},
		map[string]string{"room": RoomName(liveID)},
		nil,
	)
	if err != nil {
		return err
	}
	if status == http.StatusOK || status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("livekit DeleteRoom returned HTTP %d", status)
}

// IsPublisherPresent checks read-only media control state. Viewer presence and
// local UI heartbeats never count as evidence that the seller is broadcasting.
func IsPublisherPresent(ctx context.Context, liveID, sellerID string) (bool, error) {
	var result struct {
		Participants []struct {
			Identity string          `json:"identity"`
			State    json.RawMessage `json:"state"`
			Tracks   []struct {
				Source json.RawMessage `json:"source"`
			} `json:"tracks"`
		} `json:"participants"`
	}
	room := RoomName(liveID)
	status, err := callRoomService(
		ctx,
		"ListParticipants",
		jwt.MapClaims{"roomAdmin": true, "room": room},
		map[string]string{"room": room},
		&result,
	)
	if status == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("livekit ListParticipants returned HTTP %d", status)
	}
	for _, p := range result.Participants {
		if p.Identity != "seller-"+sellerID || (string(p.State) != `"ACTIVE"` && string(p.State) != "2") {
			continue
		}
		for _, track := range p.Tracks {
			switch string(track.Source) {
			case `"CAMERA"`, `"MICROPHONE"`, "1", "2":
				return true, nil
			}
		}
	}
	return false, nil
}
