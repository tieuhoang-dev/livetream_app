package config

import "testing"

func TestOTPGlobalDailyLimit(t *testing.T){
	t.Setenv("OTP_GLOBAL_DAILY_LIMIT","")
	if n,err:=OTPGlobalDailyLimit();err!=nil||n!=100{t.Fatal(n,err)}
	t.Setenv("OTP_GLOBAL_DAILY_LIMIT","25")
	if n,err:=OTPGlobalDailyLimit();err!=nil||n!=25{t.Fatal(n,err)}
	for _,raw:=range []string{"0","-1","100001","abc","1.5"}{
		t.Setenv("OTP_GLOBAL_DAILY_LIMIT",raw)
		if _,err:=OTPGlobalDailyLimit();err==nil{t.Fatal("invalid budget accepted")}
	}
}
