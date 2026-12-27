package matchruntime

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestRoundExpiresWithoutAdvancingUnclaimedAI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, err := NewRound("test", "test-token", []Slot{{Name: "You"}, {Name: "AI", Team: 1, AI: true}}, DefaultBotProfile(), time.Now().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); r.Run(t.Context()) }()
		time.Sleep(2 * time.Second)
		select {
		case <-done:
		default:
			t.Fatal("unclaimed round kept running")
		}
		if r.world.tick != 0 {
			t.Fatal("unclaimed world advanced")
		}
		if _, err := r.request(true, nil); err != errRoundClosed {
			t.Fatalf("late admission: %v", err)
		}
	})
}
