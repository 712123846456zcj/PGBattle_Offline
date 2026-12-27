package matchruntime

import "time"

// BotProfile separates probability of hitting a shot from willingness to fire.
// Values are percentages. The duel drill keeps its original baseline behavior.
type BotProfile struct {
	Accuracy   int
	Aggression int
}

func DefaultBotProfile() BotProfile { return BotProfile{Accuracy: 65, Aggression: 65} }

func (p BotProfile) Valid() bool {
	return p.Accuracy >= 0 && p.Accuracy <= 100 && p.Aggression >= 0 && p.Aggression <= 100
}

const (
	bleedTicks     = int(20 * time.Second / TickPeriod)
	reviveDuration = int(3 * time.Second / TickPeriod)
	reviveRange    = 2.0
	rescueRange    = 24.0
)

func (w *World) rescueTarget(i int) int {
	a := w.actors[i]
	best, distance := -1, rescueRange
	for j, ally := range w.actors {
		if ally.Team != a.Team || !ally.Downed || w.tick >= w.downUntil[j] || length(subtract(ally.Position, Point{50, 50})) > w.radius() {
			continue
		}
		if d := length(subtract(a.Position, ally.Position)); d < distance {
			best, distance = j, d
		}
	}
	return best
}

func (w *World) resolveImpacts(impacts [MaxPlayers]float64) {
	var standing [MaxPlayers]bool
	// Count survivors after all simultaneous impacts, not in roster order.
	for i, a := range w.actors {
		if !a.Downed && a.Health > impacts[i] {
			standing[a.Team] = true
		}
	}
	for i := range w.actors {
		a := &w.actors[i]
		if a.Downed {
			if !standing[a.Team] || w.tick >= w.downUntil[i] {
				a.Downed, a.Revive = false, 0
				w.reviveTicks[i] = 0
			}
			continue
		}
		if a.Health <= 0 || impacts[i] <= 0 {
			continue
		}
		a.Health = max(0, a.Health-impacts[i])
		if a.Health == 0 && standing[a.Team] && w.scenario != "duel" {
			a.Downed = true
			w.downUntil[i] = w.tick + bleedTicks
		}
	}
}

func (w *World) reviveTeammates(zone float64) {
	center := Point{50, 50}
	var rescuers [MaxPlayers]bool
	for i, a := range w.actors {
		if !a.AI || a.Health <= 0 || a.Downed || length(subtract(a.Position, center)) > zone-3 {
			continue
		}
		j := w.rescueTarget(i)
		if j >= 0 && length(subtract(a.Position, w.actors[j].Position)) <= reviveRange && length(subtract(w.actors[j].Position, center)) <= zone {
			rescuers[j] = true
		}
	}
	for j := range w.actors {
		if !w.actors[j].Downed {
			continue
		}
		if !rescuers[j] {
			w.reviveTicks[j], w.actors[j].Revive = 0, 0
			continue
		}
		w.reviveTicks[j]++
		w.actors[j].Revive = float64(w.reviveTicks[j]) / float64(reviveDuration)
		if w.reviveTicks[j] >= reviveDuration {
			w.actors[j].Health, w.actors[j].Downed, w.actors[j].Revive = 35, false, 0
			w.reviveTicks[j] = 0
		}
	}
}
