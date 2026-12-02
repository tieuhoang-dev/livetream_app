package main

import (
 "context"
 "errors"
 "fmt"
 "io"
 "net"
 "net/http"
 "os"
 "os/exec"
 "path/filepath"
 "strconv"
 "strings"
 "regexp"
 "sync"
 "net/url"
 "time"

 "github.com/google/uuid"
 "livesteam_app/internal/teststack"
)

func reserveTCP()(net.Listener,int,error){
 l,e:=net.Listen("tcp4","127.0.0.1:0")
 if e!=nil{return nil,0,e}
 return l,l.Addr().(*net.TCPAddr).Port,nil
}

// A native child avoids Docker Desktop NAT/ICE problems. Never use an
// existing server, inherited credentials, .env, or a user-supplied URL.
func runMediaVerification(parent context.Context,root,binary string,env map[string]string,out io.Writer,race bool)error{
 path,err:=exec.LookPath(binary)
 if err!=nil{return errors.New("livekit-server executable not found; use -livekit-bin")}
 path,err=filepath.Abs(path);if err!=nil{return err}
 temp,err:=os.MkdirTemp("","livemart-media-test-");if err!=nil{return err};defer os.RemoveAll(temp)
 a,port,err:=reserveTCP();if err!=nil{return err};defer a.Close()
 b,tcp,err:=reserveTCP();if err!=nil{return err};defer b.Close()
 udp,err:=net.ListenPacket("udp4","127.0.0.1:0");if err!=nil{return err};defer udp.Close()
 udpPort:=udp.LocalAddr().(*net.UDPAddr).Port
 key,secret:="test"+uuid.NewString(),uuid.NewString()+uuid.NewString()
 yaml:=fmt.Sprintf("port: %d\nbind_addresses: [127.0.0.1]\nrtc:\n  tcp_port: %d\n  udp_port: %d\n  use_external_ip: false\n  enable_loopback_candidate: true\n  ips:\n    includes: [127.0.0.0/8]\nkeys:\n  %s: %s\n",port,tcp,udpPort,key,secret)
 cfg:=filepath.Join(temp,"livekit.yaml")
 if err:=os.WriteFile(cfg,[]byte(yaml),0600);err!=nil{return err}
 a.Close();b.Close();udp.Close()
 ctx,cancel:=context.WithCancel(parent);defer cancel()
 // Clean environment includes no inherited LIVEKIT_, REDIS_, or test creds
 // for the server. Child logs are suppressed to avoid printing tokens.
 proc:=exec.CommandContext(ctx,path,"--config",cfg,"--node-ip","127.0.0.1")
 proc.Dir=temp;proc.Env=teststack.Environ(teststack.CleanEnv(os.Environ()))
 proc.Stdout,proc.Stderr=io.Discard,io.Discard
 if err:=proc.Start();err!=nil{return errors.New("cannot start isolated LiveKit process")}
 done:=make(chan error,1);go func(){done<-proc.Wait()}()
 exited:=false
 defer func(){cancel();if !exited{<-done}}()
 addr:=fmt.Sprintf("127.0.0.1:%d",port)
 ready,stop:=context.WithTimeout(ctx,20*time.Second);defer stop()
 client:=&http.Client{Timeout:time.Second,Transport:&http.Transport{Proxy:nil},CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}}
 for{
  select{case <-done:exited=true;return errors.New("isolated LiveKit process exited before readiness");case <-ready.Done():return errors.New("isolated LiveKit startup timed out");default:}
  req,_:=http.NewRequestWithContext(ready,http.MethodGet,"http://"+addr+"/",nil)
  if resp,e:=client.Do(req);e==nil{resp.Body.Close();if resp.StatusCode==200{break}}
  select{case <-ready.Done():return ready.Err();case <-time.After(200*time.Millisecond):}
 }
 if err:=runMediaSDK(ctx,root,temp,"local","ws://"+addr,"http://"+addr,key,secret,env,out,race);err!=nil{return err}
 select{case <-done:exited=true;return errors.New("LiveKit exited during verification");default:}
 return nil
}

type cloudMediaSettings struct{URL,APIURL,Key,Secret string}

// Only explicit test-file credentials. Never read application .env, inherit
// production LIVEKIT_* variables, or accept arbitrary hosts/control URLs.
func readCloudMediaSettings(v map[string]string)(cloudMediaSettings,error){
 if v["TEST_LIVEKIT_CLOUD_DEDICATED"]!="true"{return cloudMediaSettings{},errors.New("set TEST_LIVEKIT_CLOUD_DEDICATED=true in .env.test only for a separate empty Cloud test project")}
 raw:=strings.TrimSpace(v["TEST_LIVEKIT_CLOUD_URL"])
 u,err:=url.Parse(raw)
 if err!=nil||u.Scheme!="wss"||!strings.HasSuffix(u.Hostname(),".livekit.cloud")||u.Hostname()==".livekit.cloud"||u.Host!=u.Hostname()||u.Path!=""||u.RawQuery!=""||u.ForceQuery||u.User!=nil||u.Fragment!=""||u.Opaque!=""||strings.ContainsAny(raw,"*%\\?# \r\n\t"){
  return cloudMediaSettings{},errors.New("TEST_LIVEKIT_CLOUD_URL must be wss://<test-project>.livekit.cloud without a path")
 }
 key,secret:=v["TEST_LIVEKIT_CLOUD_API_KEY"],v["TEST_LIVEKIT_CLOUD_API_SECRET"]
 if strings.TrimSpace(key)!=key||key==""||strings.TrimSpace(secret)!=secret||len(secret)<32||strings.ContainsAny(key+secret,"\r\n\t "){return cloudMediaSettings{},errors.New("set dedicated Cloud API key and secret in .env.test")}
 return cloudMediaSettings{raw,"https://"+u.Host,key,secret},nil
}

// Avoid leaking exact test credentials or compact JWTs from SDK diagnostics.
// Buffer complete lines so tokens split across Write calls are still redacted.
// Oversize lines are discarded, not emitted in partial unsanitized form.
type mediaLog struct{
 mu sync.Mutex
 out io.Writer
 key,secret string
 pending []byte
 dropping bool
}
var compactJWT=regexp.MustCompile(`[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
func (w *mediaLog) emit(b []byte)error{
 s:=strings.ReplaceAll(string(b),w.secret,"[redacted]")
 s=strings.ReplaceAll(s,w.key,"[redacted]")
 s=compactJWT.ReplaceAllString(s,"[redacted-token]")
 _,err:=io.WriteString(w.out,s);return err
}
func (w *mediaLog) Write(b []byte)(int,error){
 w.mu.Lock();defer w.mu.Unlock()
 for _,v:=range b{
  if w.dropping{if v=='\n'{w.dropping=false};continue}
  w.pending=append(w.pending,v)
  if len(w.pending)>256*1024{w.pending=nil;w.dropping=v!='\n';if _,e:=io.WriteString(w.out,"[oversize media log line omitted]\n");e!=nil{return 0,e};continue}
  if v=='\n'{if e:=w.emit(w.pending);e!=nil{return 0,e};w.pending=nil}
 }
 return len(b),nil
}
func (w *mediaLog) flush()error{
 w.mu.Lock();defer w.mu.Unlock()
 if len(w.pending)==0{return nil};e:=w.emit(w.pending);w.pending=nil;return e
}
func runCloudMediaVerification(ctx context.Context,root string,s cloudMediaSettings,env map[string]string,out io.Writer,race bool)error{
 temp,err:=os.MkdirTemp("","livemart-cloud-media-test-");if err!=nil{return err};defer os.RemoveAll(temp)
 redacted:=&mediaLog{out:out,key:s.Key,secret:s.Secret}
 err=runMediaSDK(ctx,root,temp,"cloud",s.URL,s.APIURL,s.Key,s.Secret,env,redacted,race)
 return errors.Join(err,redacted.flush())
}
func runMediaSDK(ctx context.Context,root,temp,mode,ws,api,key,secret string,env map[string]string,out io.Writer,race bool)error{
 // Keep SDK dependencies outside production go.mod and working tree. The
 // temporary test module resolves pinned SDK versions through normal Go sums.
 for _,name:=range []string{"go.mod","media_test.go"}{
  raw,e:=os.ReadFile(filepath.Join(root,"integration","livekit",name));if e!=nil{return e}
  if name=="go.mod"{raw=append(raw,[]byte("\nreplace livesteam_app => "+strconv.Quote(filepath.ToSlash(root))+"\n")...)}
  if e:=os.WriteFile(filepath.Join(temp,name),raw,0600);e!=nil{return e}
 }
 childEnv:=map[string]string{}
 for k,v:=range env{childEnv[k]=v}
 childEnv["GOWORK"]="off";childEnv["APP_ENV"]="test"
 childEnv["TEST_REAL_MEDIA"]="1";childEnv["TEST_MEDIA_MODE"]=mode;childEnv["LIVEKIT_URL"]=ws;childEnv["LIVEKIT_API_URL"]=api
 childEnv["LIVEKIT_API_KEY"]=key;childEnv["LIVEKIT_API_SECRET"]=secret
 args:=[]string{"test","-mod=mod","-v","-count=1","-timeout=4m"}
 if race{args=append(args,"-race")}
 args=append(args,"./...")
 cmd:=exec.CommandContext(ctx,"go",args...)
 cmd.Dir=temp;cmd.Env=teststack.Environ(childEnv);cmd.Stdout,cmd.Stderr=out,out
 if err:=cmd.Run();err!=nil{return errors.New("real LiveKit verification failed")}
 return nil
}
