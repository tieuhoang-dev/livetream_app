package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestReconcileCLIRequiresExplicitDatabase(t *testing.T){
	for _,args:=range [][]string{nil,{"-batch","0"},{"-batch","501"},{"-timeout","0s"},{"-timeout","11m"},{"unexpected"}}{
		var out,errOut bytes.Buffer
		getenv:=func(k string)string{if k=="DATABASE_URL"{return "production-secret"};return ""}
		if code:=run(context.Background(),args,getenv,&out,&errOut);code!=1||out.Len()!=0||strings.Contains(errOut.String(),"production-secret"){t.Fatal("unsafe CLI behavior",args,code)}
	}
}
func TestReconcileCLIInvalidDSN(t *testing.T){
	var out,errOut bytes.Buffer
	if code:=run(context.Background(),nil,func(string)string{return "private-secret-invalid-dsn"},&out,&errOut);code!=1||out.Len()!=0||strings.Contains(errOut.String(),"private-secret"){t.Fatal("invalid DSN leaked or accepted",code,errOut.String())}
}
