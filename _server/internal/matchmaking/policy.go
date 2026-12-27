// Package matchmaking decides when a compatible queue has enough humans to
// reserve a room. Simulation and client handoff are separate responsibilities.
package matchmaking

import "time"

type Policy struct {
	Population int           // total seats, including bots
	HumanLimit int           // maximum humans in this mode
	Wait       time.Duration // hard deadline, measured from the oldest compatible entry
}

type Reservation struct {
	Humans int
	Bots   int
}

// Reserve takes a count of eligible humans already queued for this mode and
// the number of humans who could potentially enter it. A multiplayer caller
// should pass eligible, available humans, not every authenticated account.
// This function is side-effect free: the caller must reserve actual seats and
// confirm runtime readiness before announcing that players can enter a room.
func (p Policy) Reserve(queued, available int, oldest, now time.Time) (Reservation, bool) {
	if queued <= 0 || available < queued || p.Population < 1 || p.Population > 100 || p.HumanLimit < 1 || p.HumanLimit > p.Population || p.Wait < 0 {
		return Reservation{}, false
	}
	target := min(p.HumanLimit, available)
	if queued < target && p.Wait > 0 && (oldest.IsZero() || now.Sub(oldest) < p.Wait) {
		return Reservation{}, false
	}
	humans := min(queued, target)
	return Reservation{Humans: humans, Bots: p.Population - humans}, true
}
