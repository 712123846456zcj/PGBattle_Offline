package matchmaking

import (
	"testing"
	"time"
)

func TestReserve(t *testing.T) {
	now := time.Unix(10, 0)
	for _, tc := range []struct {
		name              string
		policy            Policy
		queued, available int
		elapsed           time.Duration
		want              Reservation
		ready             bool
	}{
		{"offline casual", Policy{20, 12, 5 * time.Second}, 1, 1, 0, Reservation{1, 19}, true},
		{"offline full size", Policy{100, 100, 5 * time.Second}, 1, 1, 0, Reservation{1, 99}, true},
		{"potential teammates", Policy{20, 12, 5 * time.Second}, 2, 6, 4 * time.Second, Reservation{}, false},
		{"deadline", Policy{20, 12, 5 * time.Second}, 2, 6, 5 * time.Second, Reservation{2, 18}, true},
		{"all eligible present", Policy{20, 12, 5 * time.Second}, 6, 6, 0, Reservation{6, 14}, true},
		{"human cap", Policy{20, 12, 5 * time.Second}, 13, 18, 0, Reservation{12, 8}, true},
		{"no queued players", Policy{20, 12, 0}, 0, 1, 0, Reservation{}, false},
		{"invalid population", Policy{101, 12, 0}, 1, 1, 0, Reservation{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ready := tc.policy.Reserve(tc.queued, tc.available, now.Add(-tc.elapsed), now)
			if got != tc.want || ready != tc.ready {
				t.Fatalf("got (%+v,%v), want (%+v,%v)", got, ready, tc.want, tc.ready)
			}
		})
	}
}
