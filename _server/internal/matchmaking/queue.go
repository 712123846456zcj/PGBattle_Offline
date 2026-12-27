package matchmaking

import (
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	MaxSeats     = 100
	StandardWait = 120 * time.Second
)

type Mode string

const (
	Casual   Mode = "casual"
	Standard Mode = "standard"
)

type CasualFill uint8

const (
	FillAI CasualFill = iota
	LeaveEmpty
	FillSimulated
)

// PartyTicket is a server-validated snapshot, not a client-supplied roster.
// Maps must contain canonical map keys in preference order.
type PartyTicket struct {
	ID       string
	Members  []string
	Maps     []string
	QueuedAt time.Time
}

// QueuePolicy is for one bucket (mode, perspective and team-size rules).
// CasualPopulation counts all seats; CasualHumanLimit counts only real people.
type QueuePolicy struct {
	Mode             Mode
	TeamSize         int
	CasualPopulation int
	CasualHumanLimit int
	CasualWait       time.Duration
	CasualFill       CasualFill
}

// QueuePlan contains whole parties and distinct seat kinds. It is not a live
// reservation: a caller must atomically reserve the selected tickets and get
// a ready room from the runtime before sending clients a join notification.
type QueuePlan struct {
	Map                            string
	Parties                        []string
	Humans, Bots, Simulated, Empty int
	TimedOut                       bool
}

// PlanNext picks one room rooted at the oldest queued party. Ties retain input
// order, so the caller should supply a stable queue order. eligible includes
// that party and counts available humans for the oldest party's bucket/map
// choices; it is a casual wait hint, not a substitute for enqueued tickets.
// Standard ignores eligible and waits for 100 real seats or the hard deadline.
func (p QueuePolicy) PlanNext(tickets []PartyTicket, eligible int, now time.Time) (QueuePlan, bool, error) {
	var none QueuePlan
	if p.TeamSize != 1 && p.TeamSize != 2 && p.TeamSize != 4 {
		return none, false, errors.New("team size must be 1, 2, or 4")
	}
	capacity, limit, wait := MaxSeats, MaxSeats, StandardWait
	switch p.Mode {
	case Casual:
		capacity, limit, wait = p.CasualPopulation, p.CasualHumanLimit, p.CasualWait
		if capacity < 1 || capacity > MaxSeats || limit < 1 || limit > capacity || wait < 0 || p.CasualFill > FillSimulated {
			return none, false, errors.New("invalid casual policy")
		}
	case Standard:
	default:
		return none, false, errors.New("invalid queue mode")
	}
	if len(tickets) == 0 {
		return none, false, nil
	}
	parties := slices.Clone(tickets)
	ids, players := map[string]bool{}, map[string]bool{}
	for _, t := range parties {
		if strings.TrimSpace(t.ID) == "" || ids[t.ID] || len(t.Members) < 1 || len(t.Members) > min(p.TeamSize, limit) || len(t.Maps) == 0 || t.QueuedAt.IsZero() || t.QueuedAt.After(now) {
			return none, false, errors.New("invalid party ticket")
		}
		ids[t.ID] = true
		for _, m := range t.Members {
			if strings.TrimSpace(m) == "" || players[m] {
				return none, false, errors.New("player duplicated or missing from queue ticket")
			}
			players[m] = true
		}
		maps := map[string]bool{}
		for _, m := range t.Maps {
			if strings.TrimSpace(m) == "" || maps[m] {
				return none, false, errors.New("invalid map choice")
			}
			maps[m] = true
		}
	}
	slices.SortStableFunc(parties, func(a, b PartyTicket) int { return a.QueuedAt.Compare(b.QueuedAt) })
	oldest := parties[0]
	// Pick the eligible map that seats the most humans without breaking the
	// oldest party's map choice or splitting any selected party.
	var best QueuePlan
	for _, m := range oldest.Maps {
		candidate := planMap(parties, m, limit)
		if candidate.Humans > best.Humans {
			best = candidate
		}
	}
	target := limit
	if p.Mode == Casual {
		// Never discard a selected queued human when the presence estimate lags.
		target = min(limit, max(eligible, best.Humans))
	}
	if best.Humans < target {
		if now.Sub(oldest.QueuedAt) < wait {
			return none, false, nil
		}
		best.TimedOut = true
	}
	left := capacity - best.Humans
	switch {
	case p.Mode == Standard || p.CasualFill == FillAI:
		best.Bots = left
	case p.CasualFill == FillSimulated:
		best.Simulated = left
	default:
		best.Empty = left
	}
	return best, true, nil
}

// planMap selects the largest whole-party subset that fits around the oldest
// ticket. Equal-sized subsets prefer earlier tickets on this map.
func planMap(parties []PartyTicket, mapKey string, limit int) QueuePlan {
	oldest := parties[0]
	plan := QueuePlan{Map: mapKey, Parties: []string{oldest.ID}, Humans: len(oldest.Members)}
	free := limit - plan.Humans
	if free == 0 {
		return plan
	}

	// A solution can use at most free/size parties of any one size. A later
	// ticket of that size on this map could always be replaced by an earlier
	// one, so the DP stays bounded even when the queue is long.
	var count [5]int
	var candidates []PartyTicket
	for _, ticket := range parties[1:] {
		size := len(ticket.Members)
		if count[size] < free/size && slices.Contains(ticket.Maps, mapKey) {
			count[size]++
			candidates = append(candidates, ticket)
		}
	}

	// reachable[i][n] says whether candidates[i:] can fill exactly n seats.
	// Walking forward afterwards lets us keep the oldest feasible ticket
	// first, rather than letting the DP's update order decide ties.
	reachable := make([][MaxSeats + 1]bool, len(candidates)+1)
	reachable[len(candidates)][0] = true
	for i := len(candidates) - 1; i >= 0; i-- {
		size := len(candidates[i].Members)
		for n := 0; n <= free; n++ {
			reachable[i][n] = reachable[i+1][n] || (n >= size && reachable[i+1][n-size])
		}
	}
	remaining := free
	for !reachable[0][remaining] {
		remaining--
	}
	plan.Humans += remaining
	for i, ticket := range candidates {
		if remaining == 0 {
			break
		}
		size := len(ticket.Members)
		if remaining >= size && reachable[i+1][remaining-size] {
			plan.Parties = append(plan.Parties, ticket.ID)
			remaining -= size
		}
	}
	return plan
}
