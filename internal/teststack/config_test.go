package teststack

import "testing"

func TestCleanEnv(t *testing.T) {
	env := CleanEnv([]string{"PATH=bin", "DATABASE_URL=production", "RECONCILE_DATABASE_URL=production", "redis_addr=production", "TEST_MYSQL_DSN=production", "COMPOSE_PROJECT_NAME=prod", "BREVO_API_KEY=secret", "GOFLAGS=-run=none", "LIVEKIT_API_SECRET=secret", "DEVSTACK_DOCKER_TEST=1", "CHAT_QUEUE_CAPACITY=1", "WS_CONNECTION_IP_LIMIT=1", "OTP_GLOBAL_DAILY_LIMIT=1", "APP_ENV=production", "ENABLE_TEST_STUDIO=true", "REDIS_TLS=true", "SESSION_ALLOWED_ORIGINS=https://prod.invalid"})
	if len(env) != 1 || env["PATH"] != "bin" {
		t.Fatalf("unsafe inherited environment: keys=%d", len(env))
	}
}

func TestValidateDedicatedServices(t *testing.T) {
	valid := map[string]string{"TEST_MYSQL_DSN":"root:pass@tcp(127.0.0.1:13306)/livestream_test", "TEST_MONGO_URI":"mongodb://127.0.0.1:27018", "TEST_REDIS_ADDR":"127.0.0.1:16379"}
	if err := validate(valid); err != nil { t.Fatal(err) }
	for _, tc := range []struct{ key, value string }{
		{"TEST_MYSQL_DSN","root:pass@tcp(127.0.0.1:3306)/livestream"},
		{"TEST_MYSQL_DSN","root:pass@tcp(8.8.8.8:3306)/livestream_test"},
		{"TEST_MONGO_URI","mongodb+srv://example.com"},
		{"TEST_MONGO_URI","mongodb://127.0.0.1:27018/?replicaSet=prod"},
		{"TEST_MONGO_URI","mongodb://127.0.0.1:27018,8.8.8.8:27017"},
		{"TEST_REDIS_ADDR","localhost:6379"},
		{"TEST_REDIS_ADDR","8.8.8.8:6379"},
	} {
		old := valid[tc.key]
		valid[tc.key] = tc.value
		if err := validate(valid); err == nil { t.Fatalf("unsafe setting accepted: %s", tc.key) }
		valid[tc.key] = old
	}
}
