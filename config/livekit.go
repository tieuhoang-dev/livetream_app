package config

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type LiveKitSettings struct {
	URL, APIURL, Key, Secret string
	Enabled bool
}

func validMediaOrigin(raw, plain, secure string) bool {
	u,err:=url.Parse(raw)
	if err!=nil||u==nil||u.Hostname()==""||u.User!=nil||u.Opaque!=""||
		u.Path!=""||u.RawPath!=""||u.RawQuery!=""||u.ForceQuery||u.Fragment!=""||
		strings.ContainsAny(raw,"*?#% \\\t\r\n")||strings.HasSuffix(u.Host,":")||
		(u.Scheme!=plain&&u.Scheme!=secure)||u.String()!=raw{return false}
	if p:=u.Port();p!=""{n,err:=strconv.Atoi(p);if err!=nil||n<1||n>65535{return false}}
	return true
}

// An entirely absent media configuration keeps non-media deployments usable.
// Any partial or unsafe configuration fails startup rather than silently
// weakening the media control channel.
func ReadLiveKitSettings(production bool)(LiveKitSettings,error){
	s:=LiveKitSettings{
		URL:strings.TrimRight(os.Getenv("LIVEKIT_URL"),"/"),
		APIURL:strings.TrimRight(os.Getenv("LIVEKIT_API_URL"),"/"),
		Key:os.Getenv("LIVEKIT_API_KEY"),Secret:os.Getenv("LIVEKIT_API_SECRET"),
	}
	if os.Getenv("LIVEKIT_URL")==""&&os.Getenv("LIVEKIT_API_URL")==""&&s.Key==""&&s.Secret==""{return s,nil}
	if !validMediaOrigin(s.URL,"ws","wss")||strings.TrimSpace(s.Key)==""||strings.TrimSpace(s.Secret)==""||
		strings.TrimSpace(s.Key)!=s.Key||strings.TrimSpace(s.Secret)!=s.Secret{
		return LiveKitSettings{},errors.New("invalid LiveKit configuration")
	}
	if s.APIURL==""{s.APIURL="http"+strings.TrimPrefix(s.URL,"ws")}
	if !validMediaOrigin(s.APIURL,"http","https"){return LiveKitSettings{},errors.New("invalid LIVEKIT_API_URL")}
	if production{
		if !strings.HasPrefix(s.URL,"wss://"){return LiveKitSettings{},errors.New("production LIVEKIT_URL requires wss")}
		u,_:=url.Parse(s.APIURL)
		ip:=net.ParseIP(u.Hostname())
		if u.Scheme!="https"&&(ip==nil||!ip.IsLoopback()){return LiveKitSettings{},errors.New("production LiveKit control API requires HTTPS or literal loopback HTTP")}
		distinct:=map[byte]bool{}
		for i:=0;i<len(s.Secret);i++{distinct[s.Secret[i]]=true}
		lower:=strings.ToLower(s.Secret)
		if len(s.Secret)<32||len(distinct)<12||s.Secret==os.Getenv("JWT_SECRET")||
			strings.EqualFold(s.Key,"devkey")||strings.Contains(lower,"changeme")||strings.Contains(lower,"change-me"){
			return LiveKitSettings{},errors.New("production LiveKit requires independent strong API credentials")
		}
	}
	s.Enabled=true
	return s,nil
}
