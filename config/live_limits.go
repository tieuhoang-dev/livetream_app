package config

import (
 "errors"
 "os"
 "strconv"
)
type LiveLimits struct{ PerSeller,Global int }
func ReadLiveLimits()(LiveLimits,error){
 read:=func(key string,def,max int)(int,error){
  raw:=os.Getenv(key)
  if raw==""{return def,nil}
  n,err:=strconv.Atoi(raw)
  if err!=nil||n<1||n>max{return 0,errors.New(key+" outside allowed range")}
  return n,nil
 }
 seller,err:=read("LIVE_ACTIVE_SELLER_LIMIT",32,1000)
 if err!=nil{return LiveLimits{},err}
 global,err:=read("LIVE_ACTIVE_GLOBAL_LIMIT",100,1000)
 if err!=nil{return LiveLimits{},err}
 if seller>global{return LiveLimits{},errors.New("LIVE_ACTIVE_SELLER_LIMIT exceeds global limit")}
 return LiveLimits{seller,global},nil
}
