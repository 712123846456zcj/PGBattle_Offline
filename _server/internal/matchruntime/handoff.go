package matchruntime

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const reservationTTL = 30 * time.Second

// RoomPlan is an allocated test-world roster. MapKey is the requested lobby
// map; Arena in Snapshot identifies the actual scene used for simulation.
type RoomPlan struct {
	MapKey string
	Party  string
	Roster []Slot
}

type allocation struct {
	world      *World
	readyUntil time.Time
	party      string
}

type ReadyRoom struct {
	Room       uint64    `json:"room"`
	MapKey     string    `json:"mapKey"`
	Party      string    `json:"party"`
	Population int       `json:"population"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

var (
	errRoomNotReady = errors.New("room is no longer ready; match again")
	errRoomPending  = errors.New("a room is already ready; enter or cancel it first")
)

// reserve creates a world but does not tick or publish it. Everything visible
// to the existing arena stays unchanged until enter commits the handoff.
func (l *Lab) reserve(plan RoomPlan) (ReadyRoom, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.expireLocked(now)
	if l.pending != nil {
		return ReadyRoom{}, errRoomPending
	}
	w, err := newWorld(l.generation+1, "casual", plan.Roster, l.botProfile)
	if err != nil {
		return ReadyRoom{}, err
	}
	l.generation++
	w.mapKey = plan.MapKey
	l.pending = &allocation{world: w, readyUntil: now.Add(reservationTTL), party: plan.Party}
	return l.pending.ready(), nil
}

func (a *allocation) ready() ReadyRoom {
	return ReadyRoom{Room: a.world.room, MapKey: a.world.mapKey, Party: a.party, Population: len(a.world.actors), ExpiresAt: a.readyUntil}
}

func (l *Lab) expireLocked(now time.Time) {
	if l.pending != nil && !now.Before(l.pending.readyUntil) {
		l.pending = nil
	}
}

func (l *Lab) ready() (ReadyRoom, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.now())
	if l.pending == nil {
		return ReadyRoom{}, errRoomNotReady
	}
	return l.pending.ready(), nil
}

func (l *Lab) enter(room uint64) (Snapshot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.now())
	if l.world != nil && l.world.mapKey != "" && l.world.room == room {
		return l.world.Snapshot(), nil // retry after a lost response
	}
	if l.pending == nil || l.pending.world.room != room {
		return Snapshot{}, errRoomNotReady
	}
	l.world, l.pending = l.pending.world, nil
	return l.world.Snapshot(), nil
}

func (l *Lab) cancel(room uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.now())
	if l.pending == nil || l.pending.world.room != room {
		return errRoomNotReady
	}
	l.pending = nil
	return nil
}

func (l *Lab) registerMatch(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/match", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Ticket json.RawMessage `json:"ticket"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		plan, err := l.plan(req.Ticket)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		room, err := l.reserve(plan)
		if errors.Is(err, errRoomPending) {
			writeError(w, http.StatusConflict, err)
			return
		}
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(w, http.StatusCreated, room)
	})
	mux.HandleFunc("GET /api/match", func(w http.ResponseWriter, r *http.Request) {
		room, err := l.ready()
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, room)
	})
	mux.HandleFunc("POST /api/match/enter", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Room uint64 `json:"room"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		s, err := l.enter(req.Room)
		if err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, s)
	})
	mux.HandleFunc("POST /api/match/cancel", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Room uint64 `json:"room"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		if err := l.cancel(req.Room); err != nil {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
	})
}
