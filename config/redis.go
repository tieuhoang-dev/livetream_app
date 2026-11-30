package config

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strconv"
	"strings"
	"log"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
	"livesteam_app/internal/security"
)

var RedisClient *redis.Client

// RedisOptions validates transport settings without making a connection.
// Plaintext remote production Redis requires an explicit private-network
// acknowledgement; this does not verify the network's actual isolation.
func RedisOptions(production bool) (*redis.Options,error) {
	addr:=strings.TrimSpace(os.Getenv("REDIS_ADDR"))
	if addr==""&&!production{addr="127.0.0.1:6379"}
	host,port,err:=net.SplitHostPort(addr)
	n,portErr:=strconv.Atoi(port)
	if err!=nil||host==""||portErr!=nil||n<1||n>65535||strings.ContainsAny(host," /\\@?#\t\r\n"){return nil,errors.New("REDIS_ADDR must be host:port")}
	readBool:=func(key string)(bool,error){
		switch os.Getenv(key){case "", "false":return false,nil;case "true":return true,nil;default:return false,errors.New(key+" must be true or false")}
	}
	useTLS,err:=readBool("REDIS_TLS");if err!=nil{return nil,err}
	private,err:=readBool("REDIS_PRIVATE_NETWORK");if err!=nil{return nil,err}
	password:=os.Getenv("REDIS_PASSWORD")
	ip:=net.ParseIP(host)
	if production && strings.TrimSpace(password)==""{return nil,errors.New("production Redis requires REDIS_PASSWORD")}
	if production&&!useTLS&&!private&&(ip==nil||!ip.IsLoopback()){return nil,errors.New("remote production Redis requires TLS or explicit REDIS_PRIVATE_NETWORK=true")}
	opts:=&redis.Options{Addr:addr,Username:os.Getenv("REDIS_USERNAME"),Password:password,DB:0,PoolSize:100,ContextTimeoutEnabled:true}
	if useTLS {opts.TLSConfig=&tls.Config{MinVersion:tls.VersionTLS12,ServerName:host}}
	return opts,nil
}

func ConnectRedis(ctx context.Context) error {
	opts,err:=RedisOptions(security.Production())
	if err!=nil{return err}
	client:=redis.NewClient(opts)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		client.Close()
		return err
	}

	RedisClient = client
	log.Println("Redis connected")
	return nil
}
