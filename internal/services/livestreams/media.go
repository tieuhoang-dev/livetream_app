package livestreams

import (
	"context"
	"errors"
	"log"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/database"
	"livesteam_app/internal/platform/livekit"
	"livesteam_app/internal/services/common"
)

type LiveMediaSession struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func CreateLiveMediaSession(ctx context.Context, liveID, userID string, publish bool) (LiveMediaSession, error) {
	var live models.Livestream
	if err := database.DB.WithContext(ctx).Select("id", "seller_id", "status").Take(&live, "id = ?", liveID).Error; err != nil {
		return LiveMediaSession{}, common.LookupError(err, "livestream_not_found")
	}
	if publish && live.SellerID != userID {
		return LiveMediaSession{}, errors.New("forbidden")
	}
	if live.Status != "start" {
		return LiveMediaSession{}, errors.New("livestream_not_active")
	}
	settings, err := livekit.LoadConfig()
	if err != nil {
		return LiveMediaSession{}, err
	}
	identity := "viewer-" + uuid.NewString()
	grant := jwt.MapClaims{
		"roomJoin": true, "room": livekit.RoomName(live.ID), "canPublish": publish,
		"canSubscribe": !publish, "canPublishData": false, "canUpdateOwnMetadata": false,
	}
	if publish {
		identity = "seller-" + userID
		grant["canPublishSources"] = []string{"camera", "microphone"}
	}
	token, err := settings.Sign(identity, grant)
	return LiveMediaSession{URL: settings.URL, Token: token}, err
}

func CloseLiveMediaRoom(liveID string) error {
	return livekit.DeleteRoom(liveID)
}

func EndLivestreamAndMedia(userID, liveID string) (*models.Livestream, bool, error) {
	live, err := EndLivestream(userID, liveID)
	if err != nil {
		return nil, false, err
	}
	if err := CloseLiveMediaRoom(live.ID); err != nil {
		log.Printf("Livestream %s ended, but LiveKit room cleanup failed: %v", live.ID, err)
		return live, false, nil
	}
	return live, true, nil
}
