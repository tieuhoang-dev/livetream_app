// Command reconcile performs read-only internal financial reconciliation.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"livesteam_app/config"
	"livesteam_app/internal/finance"
)

func main(){
	ctx,stop:=signal.NotifyContext(context.Background(),os.Interrupt,syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx,os.Args[1:],os.Getenv,os.Stdout,os.Stderr))
}
func run(parent context.Context,args []string,getenv func(string)string,out,errOut io.Writer)int{
	flags:=flag.NewFlagSet("reconcile",flag.ContinueOnError)
	flags.SetOutput(errOut)
	batch:=flags.Int("batch",finance.DefaultBatchSize,"orders per batch (1-500)")
	timeout:=flags.Duration("timeout",60*time.Second,"maximum scan duration (1s-10m)")
	if err:=flags.Parse(args);err!=nil{if errors.Is(err,flag.ErrHelp){return 0};return 1}
	if flags.NArg()!=0||*batch<1||*batch>finance.MaxBatchSize||*timeout<time.Second||*timeout>10*time.Minute{
		fmt.Fprintln(errOut,"[reconcile] invalid batch, timeout or positional argument")
		return 1
	}
	value:=strings.TrimSpace(getenv("RECONCILE_DATABASE_URL"))
	if value==""{
		fmt.Fprintln(errOut,"[reconcile] RECONCILE_DATABASE_URL required (use SELECT-only credentials); no DATABASE_URL fallback")
		return 1
	}
	ctx,cancel:=context.WithTimeout(parent,*timeout)
	defer cancel()
	db,closeDB,err:=config.OpenReconciliationDB(ctx,value)
	if err!=nil{fmt.Fprintln(errOut,"[reconcile]",err);return 1}
	defer closeDB()
	report,err:=finance.Reconcile(ctx,db,*batch,out)
	if err!=nil{
		// Do not expose raw SQL, connection strings or malformed row values.
		var se *finance.ScanError
		if errors.As(err,&se){fmt.Fprintln(errOut,"[reconcile] incomplete report:",se.Stage)}else{fmt.Fprintln(errOut,"[reconcile] incomplete report")}
		if errors.Is(err,context.DeadlineExceeded)||ctx.Err()==context.DeadlineExceeded{fmt.Fprintln(errOut,"[reconcile] scan deadline exceeded")}
		return 1
	}
	if report.HasFindings(){return 2}
	return 0
}
