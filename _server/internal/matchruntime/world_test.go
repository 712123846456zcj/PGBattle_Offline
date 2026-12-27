package matchruntime

import (
	"errors"
	"math"
	"testing"
)

func duelRoster() []Slot {
	return []Slot{{Name: "Tester"}, {Name: "AI", Team: 1, AI: true, Skill: 50}}
}

func TestWorldRunsCombatAndFinishes(t *testing.T) {
	w, err := NewWorld(1, "duel", duelRoster())
	if err != nil {
		t.Fatal(err)
	}
	before := w.Snapshot()
	w.Tick()
	after := w.Snapshot()
	if after.Tick != 1 || after.Actors[1].Position == before.Actors[1].Position || after.Actors[0].Position != before.Actors[0].Position {
		t.Fatalf("unexpected initial movement: %+v", after)
	}
	w.actors[0].Position = Point{50, 50}
	w.actors[1].Position = Point{50, 60}
	for seq := uint64(1); seq <= 40 && !w.finished; seq++ {
		if err := w.SetInput(Input{Seq: seq, Aim: w.actors[1].Position, Act: true}); err != nil {
			t.Fatal(err)
		}
		w.Tick()
	}
	s := w.Snapshot()
	if !s.Finished || s.Winner == nil || *s.Winner != 0 || s.Actors[1].Health != 0 || s.Actors[0].Tags < 5 || s.Actors[0].Health >= 100 {
		t.Fatalf("unexpected combat result: %+v", s)
	}
	*s.Winner = 9
	s.Actors[0].Health = 0
	w.Tick()
	f := w.Snapshot()
	if f.Tick != s.Tick || f.Actors[0].Health <= 0 || *f.Winner != 0 {
		t.Fatalf("world or finished snapshot mutated: %+v", f)
	}
}

func TestInputExpiresAndValidates(t *testing.T) {
	w, err := NewWorld(1, "duel", duelRoster())
	if err != nil {
		t.Fatal(err)
	}
	start := w.Snapshot().Actors[0].Position
	if err := w.SetInput(Input{Seq: 1, Move: Point{1, 1}}); err != nil {
		t.Fatal(err)
	}
	if err := w.SetInput(Input{Seq: 1}); !errors.Is(err, ErrStaleInput) {
		t.Fatalf("replayed input: %v", err)
	}
	for _, in := range []Input{{Seq: 2, Move: Point{2, 0}}, {Seq: 2, Aim: Point{math.NaN(), 0}}} {
		if err := w.SetInput(in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid input accepted: %v", err)
		}
	}
	for range inputTTL {
		w.Tick()
	}
	stop := w.Snapshot().Actors[0].Position
	want := 9 * step * inputTTL
	if d := length(subtract(stop, start)); math.Abs(d-want) > 1e-9 {
		t.Fatalf("diagonal distance = %v, want %v", d, want)
	}
	for range inputTTL {
		w.Tick()
	}
	if after := w.Snapshot(); after.Ack != 1 || after.Actors[0].Position != stop {
		t.Fatalf("expired input still applied: %+v", after)
	}
}

func TestInvalidRoster(t *testing.T) {
	for _, slots := range [][]Slot{nil, {{Name: "A"}, {Name: "B", AI: true}}, {{Name: "A"}, {Name: "B", Team: 1}}, make([]Slot, MaxPlayers+1)} {
		if _, err := NewWorld(1, "bad", slots); err == nil {
			t.Fatalf("accepted invalid roster with %d slots", len(slots))
		}
	}
}
