package config

import (
	"crypto/tls"
	"testing"
)

func TestRedisTransportPolicy(t *testing.T){
	for _,key:=range []string{"REDIS_ADDR","REDIS_PASSWORD","REDIS_USERNAME","REDIS_TLS","REDIS_PRIVATE_NETWORK"}{t.Setenv(key,"")}
	opts,err:=RedisOptions(false)
	if err!=nil||opts.Addr!="127.0.0.1:6379"||opts.TLSConfig!=nil{t.Fatal("local defaults",err)}
	t.Setenv("REDIS_ADDR","redis.example.invalid:6380")
	if _,err:=RedisOptions(true);err==nil{t.Fatal("production accepted missing password")}
	t.Setenv("REDIS_PASSWORD","fixture-password")
	t.Setenv("REDIS_USERNAME","fixture-user")
	if _,err:=RedisOptions(true);err==nil{t.Fatal("remote plaintext accepted without private network")}
	t.Setenv("REDIS_TLS","true")
	opts,err=RedisOptions(true)
	if err!=nil||opts.TLSConfig==nil||opts.TLSConfig.InsecureSkipVerify||opts.TLSConfig.MinVersion!=tls.VersionTLS12||opts.TLSConfig.ServerName!="redis.example.invalid"||opts.Username!="fixture-user"{
		t.Fatal("unsafe TLS options",err)
	}
	t.Setenv("REDIS_TLS","false")
	t.Setenv("REDIS_PRIVATE_NETWORK","true")
	if _,err:=RedisOptions(true);err!=nil{t.Fatal(err)}
	t.Setenv("REDIS_PRIVATE_NETWORK","false")
	t.Setenv("REDIS_ADDR","127.0.0.1:6379")
	if _,err:=RedisOptions(true);err!=nil{t.Fatal(err)}
	for _,addr:=range []string{"redis://example.invalid:6379","localhost","host:0","host:65536","host:abc"}{
		t.Setenv("REDIS_ADDR",addr)
		if _,err:=RedisOptions(false);err==nil{t.Fatal("accepted invalid address",addr)}
	}
	t.Setenv("REDIS_ADDR","localhost:6379")
	t.Setenv("REDIS_TLS","maybe")
	if _,err:=RedisOptions(false);err==nil{t.Fatal("accepted invalid TLS flag")}
}
