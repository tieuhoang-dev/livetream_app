package realtime

import (
	"testing"
	"time"
)

func TestMessageBucketBurstAndRefill(t *testing.T) {
	b := newMessageBucket()
	now := b.last
	for i := 0; i < 120; i++ {
		if !b.allow(now) {
			t.Fatalf("burst rejected at %d", i)
		}
	}
	if b.allow(now) {
		t.Fatal("empty bucket allowed")
	}
	now = now.Add(time.Second)
	for i := 0; i < 60; i++ {
		if !b.allow(now) {
			t.Fatalf("refill rejected at %d", i)
		}
	}
	if b.allow(now) {
		t.Fatal("refill exceeded")
	}
}
