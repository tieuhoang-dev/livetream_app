package realtime

import (
	"math"
	"time"
)

// Per-connection emergency gate; distributed user/IP quotas are separate.
type messageBucket struct {
	tokens float64
	last time.Time
}

func newMessageBucket() messageBucket {
	return messageBucket{tokens: 120, last: time.Now()}
}

func (b *messageBucket) allow(now time.Time) bool {
	b.tokens = math.Min(120, b.tokens+math.Max(0, now.Sub(b.last).Seconds())*60)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
