// Package wslease implements distributed, expiring WebSocket admission.
package wslease

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Limits struct {
	IP, User, Session, Global int
}

const TTL = 60*time.Second
const RenewInterval = 15*time.Second
const OperationTimeout = 2*time.Second

func FromEnv() (Limits,error) {
	var result Limits
	for _,v:=range []struct{key string; fallback int; dst *int}{
		{"WS_CONNECTION_IP_LIMIT",10,&result.IP},
		{"WS_CONNECTION_USER_LIMIT",5,&result.User},
		{"WS_CONNECTION_SESSION_LIMIT",3,&result.Session},
		{"WS_CONNECTION_GLOBAL_LIMIT",1000,&result.Global},
	}{
		raw:=strings.TrimSpace(os.Getenv(v.key))
		n:=v.fallback
		if raw!="" {
			var err error
			n,err=strconv.Atoi(raw)
			if err!=nil||n<1||n>100000{return Limits{},fmt.Errorf("%s must be an integer from 1 to 100000",v.key)}
		}
		*v.dst=n
	}
	return result,nil
}
