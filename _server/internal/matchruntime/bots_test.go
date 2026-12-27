package matchruntime

import "testing"

func squadFixture(t *testing.T, p BotProfile) *World {
	t.Helper()
	w, err := newWorld(1, "casual", []Slot{{Name: "You"}, {Name: "Ally", Team: 0, Index: 1, AI: true, Skill: 50}, {Name: "Enemy", Team: 1, AI: true, Skill: 50}}, p)
	if err != nil {
		t.Fatal(err)
	}
	w.actors[0].Position, w.actors[1].Position, w.actors[2].Position = Point{50, 50}, Point{49, 50}, Point{60, 50}
	return w
}

func TestBotsReviveWithoutFinishingDownedEnemy(t *testing.T) {
	w := squadFixture(t, BotProfile{Accuracy: 100, Aggression: 100})
	w.actors[0].Health = 1
	w.Tick()
	if !w.actors[0].Downed || w.actors[0].Health != 0 {
		t.Fatalf("actor was not downed: %+v", w.actors[0])
	}
	enemy := w.actors[2]
	for range reviveDuration - 2 {
		w.Tick()
		for _, p := range w.pulses {
			if p.Tick == w.tick && p.From == enemy.ID && p.To == w.actors[0].ID {
				t.Fatal("enemy targeted a downed actor")
			}
		}
		if !w.actors[0].Downed {
			t.Fatal("revived too early")
		}
	}
	w.Tick()
	if a := w.actors[0]; a.Downed || a.Health != 35 || a.Revive != 0 {
		t.Fatalf("teammate did not revive actor: %+v", a)
	}
}

func TestBleedoutAndTeamWipe(t *testing.T) {
	for _, wipe := range []bool{false, true} {
		w := squadFixture(t, BotProfile{})
		var impacts [MaxPlayers]float64
		impacts[0] = 100
		w.resolveImpacts(impacts)
		if !w.actors[0].Downed {
			t.Fatal("expected knock")
		}
		impacts[0] = 0
		if wipe {
			impacts[1] = 100
		} else {
			w.tick = w.downUntil[0]
		}
		w.resolveImpacts(impacts)
		if a := w.actors[0]; a.Downed || a.Health != 0 || a.Revive != 0 {
			t.Fatalf("not eliminated (wipe=%v): %+v", wipe, a)
		}
	}
}

func TestAccuracyAndAggressionIndependent(t *testing.T) {
	for _, tc := range []struct {
		p         BotProfile
		fire, hit bool
	}{
		{BotProfile{0, 100}, true, false}, {BotProfile{100, 100}, true, true}, {BotProfile{100, 0}, false, false},
	} {
		w := squadFixture(t, tc.p)
		w.Tick()
		if fired := len(w.pulses) > 0; fired != tc.fire {
			t.Fatalf("%+v: fire = %v", tc.p, fired)
		}
		if hit := w.actors[0].Health < 100 || w.actors[1].Health < 100 || w.actors[2].Health < 100; hit != tc.hit {
			t.Fatalf("%+v: hit = %v", tc.p, hit)
		}
		for _, p := range w.pulses {
			if p.Miss == tc.hit {
				t.Fatalf("invalid shot event: %+v", p)
			}
		}
	}
}
