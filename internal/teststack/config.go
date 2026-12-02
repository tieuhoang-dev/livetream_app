// Package teststack owns only disposable local test services and settings.
package teststack

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// CleanEnv strips application credentials, inherited test settings and
// Compose overrides. Only explicit test settings are added afterwards.
func CleanEnv(entries []string) map[string]string {
	env := map[string]string{}
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" { continue }
		upper := strings.ToUpper(key)
		switch upper {
		case "DATABASE_URL", "FROM_EMAIL", "PORT", "TRUSTED_PROXIES", "DEVSTACK_DOCKER_TEST", "GOFLAGS", "GIN_MODE", "APP_ENV", "ENABLE_TEST_STUDIO":
			continue
		}
		blocked := false
		for _, prefix := range []string{"TEST_", "RECONCILE_", "MONGO_", "REDIS_", "JWT_", "OTP_", "WS_CONNECTION_", "CHAT_QUEUE_", "SESSION_", "LIVEKIT_", "LIVE_ACTIVE_", "OBSERVABILITY_", "SMTP_", "BREVO_", "GHN_", "GEOCODING_", "API_RATE_", "DEV_", "COMPOSE_"} {
			if strings.HasPrefix(upper, prefix) { blocked = true; break }
		}
		if !blocked { env[key] = value }
	}
	return env
}

func Environ(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env { keys = append(keys, key) }
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys { result = append(result, key+"="+env[key]) }
	return result
}

func localAddress(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil { return false }
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 { return false }
	ip := net.ParseIP(host)
	// Require literal loopback addresses, not DNS names or remote hosts.
	return ip != nil && ip.IsLoopback()
}

func validate(env map[string]string) error {
	cfg, err := mysql.ParseDSN(env["TEST_MYSQL_DSN"])
	if err != nil || cfg.Net != "tcp" || !localAddress(cfg.Addr) ||
		!regexp.MustCompile(`^[a-zA-Z0-9_]+_test$`).MatchString(cfg.DBName) {
		return errors.New("TEST_MYSQL_DSN must use literal loopback TCP and a database ending in _test")
	}
	uri, err := url.Parse(env["TEST_MONGO_URI"])
	if err != nil || uri.Scheme != "mongodb" || !localAddress(uri.Host) || uri.RawQuery != "" || uri.User != nil || uri.Path != "" {
		return errors.New("TEST_MONGO_URI must be mongodb://127.0.0.1:port (dedicated standalone test server)")
	}
	if !localAddress(env["TEST_REDIS_ADDR"]) {
		return errors.New("TEST_REDIS_ADDR must use literal loopback host:port")
	}
	return nil
}

// Preflight refuses a nonempty SQL database or Redis DB 0. It never deletes
// data. External mode still requires an explicitly dedicated Mongo instance.
func Preflight(ctx context.Context, env map[string]string) error {
	if err := validate(env); err != nil { return err }
	db, err := sql.Open("mysql", env["TEST_MYSQL_DSN"])
	if err != nil { return errors.New("cannot open test MySQL") }
	defer db.Close()
	if err := db.PingContext(ctx); err != nil { return errors.New("cannot connect to test MySQL; check local service and credentials") }
	var count int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE()").Scan(&count); err != nil || count != 0 {
		return errors.New("test MySQL database must be empty; use a fresh disposable database")
	}
	m, err := mongo.Connect(ctx, options.Client().ApplyURI(env["TEST_MONGO_URI"]))
	if err != nil { return errors.New("cannot open test MongoDB") }
	defer m.Disconnect(context.Background())
	if err := m.Ping(ctx, nil); err != nil { return errors.New("cannot connect to test MongoDB") }
	names, err := m.ListDatabaseNames(ctx, bson.D{})
	if err != nil { return errors.New("cannot inspect test MongoDB databases") }
	for _, name := range names {
		if name != "admin" && name != "local" && name != "config" {
			return errors.New("test MongoDB must not contain application databases; use a fresh disposable instance")
		}
	}
	r := redis.NewClient(&redis.Options{Addr: env["TEST_REDIS_ADDR"], MaxRetries: -1})
	defer r.Close()
	if err := r.Ping(ctx).Err(); err != nil { return errors.New("cannot connect to test Redis") }
	if size, err := r.DBSize(ctx).Result(); err != nil || size != 0 {
		return errors.New("test Redis DB 0 must be empty; start a fresh disposable instance")
	}
	return nil
}
