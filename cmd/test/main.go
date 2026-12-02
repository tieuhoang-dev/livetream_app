// Command test runs the backend suite against isolated test dependencies.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"livesteam_app/internal/teststack"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "[test]", err)
		os.Exit(1)
	}
}

func run() (result error) {
	unit := flag.Bool("unit", false, "run without integration service credentials")
	external := flag.Bool("external", false, "use dedicated local services from .env.test instead of Docker")
	race := flag.Bool("race", false, "enable Go race detector (requires CGO compiler)")
 media := flag.Bool("media",false,"also run real LiveKit WebRTC integration (requires local livekit-server binary)")
 baseline := flag.Bool("baseline",false,"run isolated low-load measurement after the normal suite")
 loadHTTP := flag.Bool("load-http",false,"run progressive isolated HTTP/database load after regression")
 loadWS := flag.Bool("load-ws",false,"run isolated WebSocket/chat capacity tests after regression")
 stress := flag.Bool("stress",false,"run extreme load and recovery against disposable Docker services")
 stressMode := flag.String("stress-mode","all","all, http, hot, sockets, chat, comments, queue, combined, faults or reconnect")
 stressSockets := flag.Int("stress-sockets",8000,"socket safety ceiling (1000..20000)")
 wsMode := flag.String("ws-mode","all","all, idle, chat, comments or queue (requires -load-ws)")
 loadMode := flag.String("load-mode","mixed","mixed, read, write, protected or hot (requires -load-http)")
 cloud := flag.Bool("media-cloud",false,"run real WebRTC tests on an explicitly dedicated LiveKit Cloud project from .env.test")
 livekitBin := flag.String("livekit-bin","livekit-server","path to local LiveKit server executable for -media")
	flag.Parse()
 if *stress && (*unit || *external || *media || *cloud || *baseline || *loadHTTP || *loadWS) {
  return errors.New("-stress requires disposable Docker mode and is exclusive")
 }
 if *stress {
  switch *stressMode {case "all","http","hot","sockets","chat","comments","queue","combined","faults","reconnect":default:return errors.New("invalid -stress-mode")}
  if *stressSockets<1000||*stressSockets>20000{return errors.New("-stress-sockets must be 1000..20000")}
 }else if *stressMode!="all"||*stressSockets!=8000{return errors.New("stress flags require -stress")}
 if *loadWS && (*unit || *external || *media || *cloud || *baseline || *loadHTTP) {
  return errors.New("-load-ws requires disposable Docker mode and cannot combine with other measurement modes")
 }
 if *loadWS {
  switch *wsMode {case "all","idle","chat","comments","queue": default: return errors.New("invalid -ws-mode")}
 } else if *wsMode!="all" {return errors.New("-ws-mode requires -load-ws")}
 if *loadHTTP && (*unit || *external || *media || *cloud || *baseline) {
  return errors.New("-load-http requires disposable Docker mode and cannot combine with baseline or media")
 }
 if *loadHTTP {
  switch *loadMode {case "mixed","read","write","protected","hot": default: return errors.New("invalid -load-mode")}
 } else if *loadMode!="mixed" {return errors.New("-load-mode requires -load-http")}
	if flag.NArg() != 0 || (*unit && *external) || ((*media || *cloud) && (*unit || *external)) || (*media && *cloud) || (*baseline && (*unit || *external || *media || *cloud)) {
		return errors.New("-media, -media-cloud and -baseline are mutually exclusive and require disposable Docker mode; no positional arguments")
	}
	root, err := os.Getwd()
	if err != nil { return err }
	if _, err := os.Stat(filepath.Join(root, "compose.test.yml")); err != nil {
		return errors.New("run from repository root")
	}
	values, err := godotenv.Read(filepath.Join(root, ".env.test"))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) || *external {
			return errors.New("cannot read .env.test; use .env.test.example")
		}
		values = map[string]string{}
	}
 var cloudSettings cloudMediaSettings
 if *cloud {
  cloudSettings,err=readCloudMediaSettings(values)
  if err!=nil{return err}
 }
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// Do not follow a pre-existing symlink for the output log.
	logPath := filepath.Join(root, "security-test.log")
	if info, err := os.Lstat(logPath); err == nil && !info.Mode().IsRegular() {
		return errors.New("security-test.log must be a regular file")
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil { return err }
	defer logFile.Close()
	output := io.MultiWriter(os.Stdout, logFile)
	env := teststack.CleanEnv(os.Environ())
	env["GIN_MODE"] = "test"
	if !*unit {
		if *external {
			for _, key := range []string{"TEST_MYSQL_DSN", "TEST_MONGO_URI", "TEST_REDIS_ADDR"} {
				env[key] = strings.TrimSpace(values[key])
			}
		} else {
			stack, err := teststack.New(root, env, output, uuid.NewString())
			if err != nil { return err }
			defer func() {
				if err := stack.Close(); err != nil {
					result = errors.Join(result, err)
				}
			}()
			fmt.Fprintln(output, "[test] Starting disposable Docker test services")
			if err := stack.Start(ctx, env); err != nil { return err }
		}
		dockerTest := values["DEVSTACK_DOCKER_TEST"]
		if dockerTest == "" && !*external { dockerTest = "1" }
		if dockerTest != "" && dockerTest != "0" && dockerTest != "1" {
			return errors.New("DEVSTACK_DOCKER_TEST must be 0 or 1")
		}
		env["DEVSTACK_DOCKER_TEST"] = dockerTest
		if *external && dockerTest == "1" {
			fmt.Fprintln(output, "[test] Docker lifecycle test enabled for external mode")
		}
		fmt.Fprintln(output, "[test] Checking dedicated MySQL, MongoDB and Redis")
		probeCtx, stop := context.WithTimeout(ctx, 20*time.Second)
		err := teststack.Preflight(probeCtx, env)
		stop()
		if err != nil { return err }
	} else {
		fmt.Fprintln(output, "[test] Unit mode: integration tests intentionally skipped")
	}
	args := []string{"test", "-p", "1", "-v", "-count=1", "-timeout=15m"}
	if *race { args = append(args, "-race") }
	args = append(args, "./...")
	fmt.Fprintln(output, "[test] go", strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir, cmd.Env = root, teststack.Environ(env)
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(output, "[test] FAIL; see security-test.log")
		return err
	}
 if *baseline{
  fmt.Fprintln(output,"[test] Running low-load system baseline (disposable services)")
  env["TEST_BASELINE"]="1"
  args:=[]string{"test","-tags","baseline","-v","-count=1","-timeout=3m","-run","^TestSystemBaseline$"}
  if *race{args=append(args,"-race")}
  args=append(args,"./internal/app")
  cmd:=exec.CommandContext(ctx,"go",args...)
  cmd.Dir,cmd.Env=root,teststack.Environ(env);cmd.Stdout,cmd.Stderr=output,output
  if err:=cmd.Run();err!=nil{fmt.Fprintln(output,"[test] FAIL; baseline");return err}
 }
 if *loadHTTP {
  fmt.Fprintln(output,"[test] Running progressive HTTP/database load:",*loadMode)
  env["TEST_HTTP_LOAD"]="1"
  env["TEST_HTTP_LOAD_MODE"]=*loadMode
  args:=[]string{"test","-tags","loadhttp","-v","-count=1","-timeout=12m","-run","^(TestHTTPDatabaseLoad|TestLoadStopPolicy)$"}
  if *race {args=append(args,"-race")}
  args=append(args,"./internal/app")
  cmd:=exec.CommandContext(ctx,"go",args...)
  cmd.Dir,cmd.Env=root,teststack.Environ(env);cmd.Stdout,cmd.Stderr=output,output
  if err:=cmd.Run();err!=nil{fmt.Fprintln(output,"[test] FAIL; load harness or integrity");return err}
 }
 if *loadWS {
  modes:=[]string{*wsMode}
  if *wsMode=="all"{modes=[]string{"idle","chat","comments","queue"}}
  for _,mode:=range modes{
   fmt.Fprintln(output,"[test] Running progressive WebSocket/chat load:",mode)
   env["TEST_WS_LOAD"]="1";env["TEST_WS_LOAD_MODE"]=mode
   args:=[]string{"test","-tags","loadhttp,loadws","-v","-count=1","-timeout=12m","-run","^TestWebSocketChatLoad$"}
   if *race{args=append(args,"-race")}
   args=append(args,"./internal/app")
   cmd:=exec.CommandContext(ctx,"go",args...)
   cmd.Dir,cmd.Env=root,teststack.Environ(env);cmd.Stdout,cmd.Stderr=output,output
   if err:=cmd.Run();err!=nil{fmt.Fprintln(output,"[test] FAIL; WS load harness or integrity:",mode);return err}
  }
 }
 if *stress {
  modes:=[]string{*stressMode}
  if *stressMode=="all"{modes=[]string{"http","hot","sockets","chat","comments","queue","combined","reconnect","faults"}}
  for _,mode:=range modes{
   fmt.Fprintln(output,"[test] Running isolated extreme stress/recovery:",mode)
   env["TEST_STRESS"]="1";env["TEST_STRESS_MODE"]=mode;env["TEST_STRESS_SOCKETS"]=fmt.Sprint(*stressSockets)
   args:=[]string{"test","-tags","loadhttp,loadws,stressload","-v","-count=1","-timeout=25m","-run","^(TestExtremeStressRecovery|TestStressStopPolicy)$"}
   if *race{args=append(args,"-race")}
   args=append(args,"./internal/app")
   cmd:=exec.CommandContext(ctx,"go",args...)
   cmd.Dir,cmd.Env=root,teststack.Environ(env);cmd.Stdout,cmd.Stderr=output,output
   if err:=cmd.Run();err!=nil{fmt.Fprintln(output,"[test] FAIL; stress recovery or integrity:",mode);return err}
  }
 }
	if *media {
  fmt.Fprintln(output,"[test] Running real LiveKit WebRTC verification")
  if err:=runMediaVerification(ctx,root,*livekitBin,env,output,*race);err!=nil{fmt.Fprintln(output,"[test] FAIL; real LiveKit verification");return err}
 }else if *cloud{
  fmt.Fprintln(output,"[test] Running real LiveKit Cloud WebRTC verification (dedicated test project)")
  if err:=runCloudMediaVerification(ctx,root,cloudSettings,env,output,*race);err!=nil{fmt.Fprintln(output,"[test] FAIL; LiveKit Cloud verification");return err}
 }else{fmt.Fprintln(output,"[test] Real LiveKit verification not requested; use -media or -media-cloud")}
 fmt.Fprintln(output, "[test] PASS; review SKIP entries in security-test.log")
	return nil
}
