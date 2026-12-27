package matchruntime

import (
	"errors"
	"testing"
	"time"
)

func TestReservationDoesNotTickAndExpires(t *testing.T) {
	l := NewLab(nil, nil)
	now := time.Unix(50, 0)
	l.now = func() time.Time { return now }
	plan := RoomPlan{MapKey: "erangel_airoyale", Party: "squad", Roster: duelRoster()}
	a, err := l.reserve(plan)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		l.Tick()
	}
	if _, err = l.snapshot(); !errors.Is(err, ErrNoMatch) {
		t.Fatalf("pending room leaked: %v", err)
	}
	now = a.ExpiresAt
	if _, err = l.enter(a.Room); !errors.Is(err, errRoomNotReady) {
		t.Fatalf("entered expired room: %v", err)
	}
	b, err := l.reserve(plan)
	if err != nil || a.Room == b.Room {
		t.Fatalf("second reservation = %+v, %v", b, err)
	}
	if err = l.cancel(a.Room); !errors.Is(err, errRoomNotReady) {
		t.Fatalf("stale cancel touched new room: %v", err)
	}
	for range 20 {
		l.Tick()
	}
	s, err := l.enter(b.Room)
	if err != nil || s.Tick != 0 || s.MapKey != plan.MapKey || s.Arena == s.MapKey {
		t.Fatalf("bad handoff: %+v, %v", s, err)
	}
	l.Tick()
	s, err = l.enter(b.Room)
	if err != nil || s.Tick != 1 {
		t.Fatalf("enter retry restarted simulation: %+v, %v", s, err)
	}
}
