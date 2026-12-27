package matchruntime

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// RoundProtocol identifies a first-party simulation protocol, not a native
// PUBG transport. A round is isolated from the mutable multi-scenario Lab.
const RoundProtocol = "repubg-round-dev/1"

var errRoundClosed = errors.New("round no longer available")

type Round struct {
	mu              sync.Mutex
	world           *World
	id, token       string
	now             func() time.Time
	enterBy, playBy time.Time
	claimed, closed bool
}

func NewRound(id, token string, roster []Slot, profile BotProfile, enterBy time.Time) (*Round, error) {
	if id == "" || token == "" || !enterBy.After(time.Now()) {
		return nil, errors.New("missing or expired round admission")
	}
	world, err := newWorld(1, "casual", roster, profile)
	if err != nil {
		return nil, err
	}
	return &Round{world: world, id: id, token: token, enterBy: enterBy, now: time.Now}, nil
}

// Run blocks until cancellation, expiry, or the post-round result window ends.
// Before claim, not even the initial AI step is advanced.
func (r *Round) Run(ctx context.Context) {
	ticker := time.NewTicker(TickPeriod)
	defer ticker.Stop()
	defer func() { r.mu.Lock(); r.closed = true; r.mu.Unlock() }()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !r.tick() {
				return
			}
		}
	}
}

func (r *Round) expiredLocked(now time.Time) bool {
	if r.closed {
		return true
	}
	if r.claimed {
		return !now.Before(r.playBy)
	}
	return !now.Before(r.enterBy)
}

func (r *Round) tick() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.expiredLocked(now) {
		r.closed = true
		return false
	}
	if r.claimed && !r.world.finished {
		r.world.Tick()
		if r.world.finished {
			r.playBy = now.Add(15 * time.Second)
		}
	}
	return true
}

type RoundState struct {
	Protocol string `json:"protocol"`
	MatchID  string `json:"matchId"`
	Snapshot
}

func (r *Round) stateLocked() RoundState {
	return RoundState{RoundProtocol, r.id, r.world.Snapshot()}
}

func (r *Round) Handler(authority string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enter", func(w http.ResponseWriter, req *http.Request) {
		state, err := r.request(true, nil)
		roundResponse(w, state, err)
	})
	mux.HandleFunc("GET /v1/state", func(w http.ResponseWriter, req *http.Request) {
		state, err := r.request(false, nil)
		roundResponse(w, state, err)
	})
	mux.HandleFunc("POST /v1/input", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			MatchID string `json:"matchId"`
			Input
		}
		if !readJSON(w, req, &body) {
			return
		}
		if body.MatchID != r.id {
			roundResponse(w, RoundState{}, ErrStaleRoom)
			return
		}
		state, err := r.request(false, &body.Input)
		roundResponse(w, state, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if req.Host != authority || req.Header.Get("Origin") != "" {
			writeError(w, http.StatusForbidden, errors.New("local development client only"))
			return
		}
		if req.Header.Get("Authorization") != "Bearer "+r.token {
			writeError(w, http.StatusUnauthorized, errors.New("round admission required"))
			return
		}
		mux.ServeHTTP(w, req)
	})
}

func (r *Round) request(enter bool, in *Input) (RoundState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.expiredLocked(now) {
		return RoundState{}, errRoundClosed
	}
	if enter && !r.claimed {
		r.claimed = true
		r.playBy = now.Add(10 * time.Minute)
	}
	if !r.claimed {
		return RoundState{}, ErrNoMatch
	}
	if in != nil {
		if err := r.world.SetInput(*in); err != nil {
			return RoundState{}, err
		}
	}
	return r.stateLocked(), nil
}

func roundResponse(w http.ResponseWriter, state RoundState, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, state)
		return
	}
	status := http.StatusConflict
	switch {
	case errors.Is(err, ErrInvalidInput):
		status = http.StatusBadRequest
	case errors.Is(err, errRoundClosed):
		status = http.StatusGone
	}
	writeError(w, status, err)
}
