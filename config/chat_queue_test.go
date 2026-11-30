package config

import "testing"

func TestChatQueueLimits(t *testing.T){
	for _,k:=range []string{"CHAT_QUEUE_CAPACITY","CHAT_QUEUE_DLQ_CAPACITY","CHAT_QUEUE_WORKERS"}{t.Setenv(k,"")}
	got,err:=ReadChatQueueLimits()
	if err!=nil||got!=(ChatQueueLimits{5000,1000,8}){t.Fatal(got,err)}
	t.Setenv("CHAT_QUEUE_CAPACITY","20");t.Setenv("CHAT_QUEUE_DLQ_CAPACITY","10");t.Setenv("CHAT_QUEUE_WORKERS","2")
	if got,err=ReadChatQueueLimits();err!=nil||got!=(ChatQueueLimits{20,10,2}){t.Fatal(got,err)}
	for _,tc:=range []struct{k,v string}{{"CHAT_QUEUE_CAPACITY","0"},{"CHAT_QUEUE_CAPACITY","100001"},{"CHAT_QUEUE_DLQ_CAPACITY","-1"},{"CHAT_QUEUE_WORKERS","33"},{"CHAT_QUEUE_WORKERS","1.5"}}{
		t.Run(tc.k+"/"+tc.v,func(t *testing.T){t.Setenv(tc.k,tc.v);if _,err:=ReadChatQueueLimits();err==nil{t.Fatal("invalid setting accepted")}})
	}
}
