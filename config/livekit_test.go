package config

import (
	"strings"
	"testing"
)
func TestLiveKitSettings(t *testing.T){
	for _,key:=range []string{"LIVEKIT_URL","LIVEKIT_API_URL","LIVEKIT_API_KEY","LIVEKIT_API_SECRET","JWT_SECRET"}{t.Setenv(key,"")}
	if s,err:=ReadLiveKitSettings(true);err!=nil||s.Enabled{t.Fatal("disabled configuration rejected",err)}
	t.Setenv("LIVEKIT_URL","ws://localhost:7880")
	if _,err:=ReadLiveKitSettings(false);err==nil{t.Fatal("partial config accepted")}
	t.Setenv("LIVEKIT_API_KEY","devkey")
	t.Setenv("LIVEKIT_API_SECRET","secret")
	if s,err:=ReadLiveKitSettings(false);err!=nil||!s.Enabled||s.APIURL!="http://localhost:7880"{t.Fatal("local dev rejected",err)}
	if _,err:=ReadLiveKitSettings(true);err==nil{t.Fatal("unsafe production accepted")}
	t.Setenv("LIVEKIT_URL","wss://media.example.invalid")
	t.Setenv("LIVEKIT_API_KEY","key")
	t.Setenv("LIVEKIT_API_SECRET","fixture-M3aN8cQ4zB6pW7sD2tR9H5yL")
	if s,err:=ReadLiveKitSettings(true);err!=nil||s.APIURL!="https://media.example.invalid"{t.Fatal("valid production rejected",err)}
	for _,tc:=range []struct{key,value string}{
		{"LIVEKIT_URL","ws://media.example.invalid"},
		{"LIVEKIT_URL","wss://user:private@media.example.invalid"},
		{"LIVEKIT_URL","wss://media.example.invalid/path"},
		{"LIVEKIT_URL","wss://media.example.invalid:99999"},
		{"LIVEKIT_URL","wss://media.example.invalid?private"},
		{"LIVEKIT_API_URL","http://media.example.invalid"},
		{"LIVEKIT_API_URL","https://media.example.invalid:0"},
		{"LIVEKIT_API_SECRET",strings.Repeat("a",40)},
		{"LIVEKIT_API_KEY","devkey"},
		{"JWT_SECRET","fixture-M3aN8cQ4zB6pW7sD2tR9H5yL"},
	}{
		t.Run(tc.key+"/"+tc.value,func(t *testing.T){t.Setenv(tc.key,tc.value);if _,err:=ReadLiveKitSettings(true);err==nil{t.Fatal("unsafe config accepted")}})
	}
	t.Setenv("LIVEKIT_API_URL","http://127.0.0.1:7880")
	if _,err:=ReadLiveKitSettings(true);err!=nil{t.Fatal("literal loopback control rejected",err)}
}
