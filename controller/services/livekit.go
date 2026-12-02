package services

import (
 "livesteam_app/internal/observability"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"livesteam_app/config"
	"livesteam_app/models"
	"livesteam_app/internal/security"

	"github.com/golang-jwt/jwt/v5"
)

type liveKitSettings struct {
	url    string
	apiURL string
	key    string
	secret string
}

type LiveMediaSession struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func liveKitConfig() (liveKitSettings, error) {
	settings,err:=config.ReadLiveKitSettings(security.Production())
	if err!=nil||!settings.Enabled{return liveKitSettings{},errors.New("live_media_unavailable")}
	return liveKitSettings{url:settings.URL,apiURL:settings.APIURL,key:settings.Key,secret:settings.Secret},nil
}

func liveKitRoom(id string) string { return "livemart-" + id }

func (s liveKitSettings) sign(identity string, grant jwt.MapClaims) (string, error) {
	return s.signUntil(identity,grant,time.Now().Add(90*time.Second))
}

func (s liveKitSettings) signUntil(identity string,grant jwt.MapClaims,expiry time.Time)(string,error){
	now:=time.Now()
	if expiry.Unix()<=now.Unix(){return "",errors.New("invalid_session")}
	claims := jwt.MapClaims{
		"iss": s.key, "nbf": now.Unix(), "exp": expiry.Unix(), "video": grant,
	}
	if identity != "" {
		claims["sub"] = identity
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.secret))
}

var liveKitHTTP = &http.Client{
	Timeout:       4 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func CloseLiveMediaRoom(liveID string) error { return closeLiveMediaRoom(context.Background(),liveID) }

func closeLiveMediaRoom(ctx context.Context,liveID string) (result error) {
 started:=time.Now();defer func(){observability.Default.Observe("media","delete_room",observability.Result(result),time.Since(started))}()
	if s,err:=config.ReadLiveKitSettings(security.Production());err==nil&&!s.Enabled {
		return nil
	}
	settings, err := liveKitConfig()
	if err != nil {
		return err
	}
	token, err := settings.sign("", jwt.MapClaims{"roomCreate": true})
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"room": liveKitRoom(liveID)})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx,http.MethodPost, settings.apiURL+"/twirp/livekit.RoomService/DeleteRoom", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := liveKitHTTP.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("livekit DeleteRoom returned HTTP %d", response.StatusCode)
}

func EndLivestreamAndMedia(userID, liveID string) (*models.Livestream, bool, error) {
	live, err := EndLivestream(userID, liveID)
	if err != nil {
		return nil, false, err
	}
	closed,err:=tryLiveCleanup(context.Background(),live.ID,true)
 if err!=nil{log.Print("Live media cleanup pending")}
 return live,closed,nil
}

// ListParticipants is read-only. Parse the complete bounded response; never
// accept a truncated JSON prefix as evidence of a valid publisher.
type liveParticipant struct {
	Identity string `json:"identity"`
	State json.RawMessage `json:"state"`
	Tracks []struct{Source json.RawMessage `json:"source"`} `json:"tracks"`
}

func listLiveParticipants(ctx context.Context,liveID string)(_ []liveParticipant,result error){
 started:=time.Now();defer func(){observability.Default.Observe("media","list_participants",observability.Result(result),time.Since(started))}()
	settings,err:=liveKitConfig()
	if err!=nil{return nil,err}
	token,err:=settings.sign("",jwt.MapClaims{"roomAdmin":true,"room":liveKitRoom(liveID)})
	if err!=nil{return nil,err}
	body,_:=json.Marshal(map[string]string{"room":liveKitRoom(liveID)})
	req,err:=http.NewRequestWithContext(ctx,http.MethodPost,settings.apiURL+"/twirp/livekit.RoomService/ListParticipants",bytes.NewReader(body))
	if err!=nil{return nil,errors.New("live_media_unavailable")}
	req.Header.Set("Content-Type","application/json")
	req.Header.Set("Authorization","Bearer "+token)
	response,err:=liveKitHTTP.Do(req)
	if err!=nil{return nil,errors.New("live_media_unavailable")}
	defer response.Body.Close()
	if response.StatusCode==http.StatusNotFound{return nil,nil}
	if response.StatusCode!=http.StatusOK{return nil,fmt.Errorf("livekit ListParticipants returned HTTP %d",response.StatusCode)}
	const maxResponse=1<<20
	raw,err:=io.ReadAll(io.LimitReader(response.Body,maxResponse+1))
	if err!=nil||len(raw)>maxResponse{return nil,errors.New("invalid media participant response")}
	var participantResponse struct{Participants []liveParticipant `json:"participants"`}
	if err:=json.Unmarshal(raw,&participantResponse);err!=nil||len(participantResponse.Participants)>4096{return nil,errors.New("invalid media participant response")}
	return participantResponse.Participants,nil
}

func participantHasMedia(p liveParticipant)bool{
	if string(p.State)!=`"ACTIVE"`&&string(p.State)!="2"{return false}
	for _,track:=range p.Tracks{
		switch string(track.Source){case `"CAMERA"`,`"MICROPHONE"`,"1","2":return true}
	}
	return false
}

func removeLiveParticipant(ctx context.Context,liveID,identity string)(result error){
 started:=time.Now();defer func(){observability.Default.Observe("media","remove_participant",observability.Result(result),time.Since(started))}()
	settings,err:=liveKitConfig()
	if err!=nil{return err}
	if identity==""||len(identity)>512{return errors.New("invalid media participant identity")}
	room:=liveKitRoom(liveID)
	token,err:=settings.sign("",jwt.MapClaims{"roomAdmin":true,"room":room})
	if err!=nil{return err}
	body,_:=json.Marshal(map[string]string{"room":room,"identity":identity})
	req,err:=http.NewRequestWithContext(ctx,http.MethodPost,settings.apiURL+"/twirp/livekit.RoomService/RemoveParticipant",bytes.NewReader(body))
	if err!=nil{return errors.New("live_media_unavailable")}
	req.Header.Set("Content-Type","application/json")
	req.Header.Set("Authorization","Bearer "+token)
	response,err:=liveKitHTTP.Do(req)
	if err!=nil{return errors.New("live_media_unavailable")}
	defer response.Body.Close()
	if response.StatusCode==http.StatusOK||response.StatusCode==http.StatusNotFound{return nil}
	return fmt.Errorf("livekit RemoveParticipant returned HTTP %d",response.StatusCode)
}
