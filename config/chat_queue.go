package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

type ChatQueueLimits struct {
	Capacity, DeadLetterCapacity int64
	Workers int
}

func ReadChatQueueLimits() (ChatQueueLimits,error) {
	var out ChatQueueLimits
	for _,v:=range []struct{key string;fallback,max int64;dst *int64}{
		{"CHAT_QUEUE_CAPACITY",5000,100000,&out.Capacity},
		{"CHAT_QUEUE_DLQ_CAPACITY",1000,100000,&out.DeadLetterCapacity},
	}{
		n:=v.fallback
		if raw:=strings.TrimSpace(os.Getenv(v.key));raw!=""{
			var err error
			n,err=strconv.ParseInt(raw,10,64)
			if err!=nil||n<1||n>v.max{return ChatQueueLimits{},fmt.Errorf("%s must be an integer from 1 to %d",v.key,v.max)}
		}
		*v.dst=n
	}
	out.Workers=8
	if raw:=strings.TrimSpace(os.Getenv("CHAT_QUEUE_WORKERS"));raw!=""{
		n,err:=strconv.Atoi(raw)
		if err!=nil||n<1||n>32{return ChatQueueLimits{},fmt.Errorf("CHAT_QUEUE_WORKERS must be an integer from 1 to 32")}
		out.Workers=n
	}
	return out,nil
}
