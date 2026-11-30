package middlewares

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestUserIdentifier(t *testing.T) {
	id := uuid.New()
	cases := []struct {
		name  string
		key   string
		value any
		want  string
	}{
		{name: "authenticated", key: "userID", value: id, want: id.String()},
		{name: "missing"},
		{name: "wrong key", key: "user_id", value: id},
		{name: "wrong type", key: "userID", value: id.String()},
		{name: "nil UUID", key: "userID", value: uuid.Nil},
		{name: "nil value", key: "userID", value: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.key != "" {
				c.Set(tc.key, tc.value)
			}
			if got := UserIdentifier(c); got != tc.want {
				t.Fatalf("UserIdentifier() = %q, want %q", got, tc.want)
			}
		})
	}
}
