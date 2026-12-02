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
 childEnv["TEST_REAL_MEDIA"]="1";childEnv["LIVEKIT_URL"]="ws://"+addr;childEnv["LIVEKIT_API_URL"]="http://"+addr
 childEnv["LIVEKIT_API_KEY"]=key;childEnv["LIVEKIT_API_SECRET"]=secret
 args:=[]string{"test","-mod=mod","-v","-count=1","-timeout=4m"}
 if race{args=append(args,"-race")}
 args=append(args,"./...")
 cmd:=exec.CommandContext(ctx,"go",args...)
 cmd.Dir=temp;cmd.Env=teststack.Environ(childEnv);cmd.Stdout,cmd.Stderr=out,out
 if err:=cmd.Run();err!=nil{return errors.New("real LiveKit verification failed")}
 select{case <-done:exited=true;return errors.New("LiveKit exited during verification");default:}
 return nil
}
