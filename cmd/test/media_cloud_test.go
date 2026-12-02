package main

import (
 "bytes"
 "strings"
 "testing"
)
func TestCloudMediaSettings(t *testing.T){
 valid:=map[string]string{"TEST_LIVEKIT_CLOUD_DEDICATED":"true","TEST_LIVEKIT_CLOUD_URL":"wss://fixture.livekit.cloud","TEST_LIVEKIT_CLOUD_API_KEY":"fixture-key","TEST_LIVEKIT_CLOUD_API_SECRET":strings.Repeat("x",32)}
 if s,e:=readCloudMediaSettings(valid);e!=nil||s.APIURL!="https://fixture.livekit.cloud"{t.Fatal("valid cloud config rejected",e)}
 for _,tc:=range []struct{k,v string}{
 {"TEST_LIVEKIT_CLOUD_DEDICATED","false"},{"TEST_LIVEKIT_CLOUD_URL","ws://fixture.livekit.cloud"},{"TEST_LIVEKIT_CLOUD_URL","wss://fixture.livekit.cloud.evil.invalid"},{"TEST_LIVEKIT_CLOUD_URL","wss://fixture.livekit.cloud:443"},{"TEST_LIVEKIT_CLOUD_URL","wss://fixture.livekit.cloud/path"},{"TEST_LIVEKIT_CLOUD_URL","wss://user@fixture.livekit.cloud"},{"TEST_LIVEKIT_CLOUD_URL","wss://fixture.livekit.cloud?"},{"TEST_LIVEKIT_CLOUD_API_KEY",""},{"TEST_LIVEKIT_CLOUD_API_SECRET","short"},
 }{t.Run(tc.k+"/"+tc.v,func(t *testing.T){v:=map[string]string{};for k,x:=range valid{v[k]=x};v[tc.k]=tc.v;if _,e:=readCloudMediaSettings(v);e==nil{t.Fatal("invalid cloud settings accepted")}})}
}
func TestCloudMediaLogRedaction(t *testing.T){
 var b bytes.Buffer
 w:=&mediaLog{out:&b,key:"private-key",secret:"private-secret"}
 for _,s:=range []string{"private-","key private-se","cret abc.def.","ghi\n","tail"}{if _,e:=w.Write([]byte(s));e!=nil{t.Fatal(e)}}
 if e:=w.flush();e!=nil{t.Fatal(e)}
 if got:=b.String();strings.Contains(got,"private-key")||strings.Contains(got,"private-secret")||strings.Contains(got,"abc.def.ghi")||!strings.HasSuffix(got,"tail"){t.Fatal("log redaction failed")}
}
