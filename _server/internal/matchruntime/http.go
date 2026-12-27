package matchruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"sync"
	"time"
)

// Lab hosts one local room at a time. Creating a room replaces the old one.
type Lab struct {
	mu         sync.Mutex
	generation uint64
	world      *World
	pending    *allocation
	plan       func(json.RawMessage) (RoomPlan, error)
	now        func() time.Time
	roster     func(string) ([]Slot, bool)
	botProfile BotProfile
}

func NewLab(roster func(string) ([]Slot, bool), plan func(json.RawMessage) (RoomPlan, error)) *Lab {
	return &Lab{roster: roster, plan: plan, now: time.Now, botProfile: DefaultBotProfile()}
}

// SetBotProfile applies to subsequently reserved or started rooms.
func (l *Lab) SetBotProfile(profile BotProfile) error {
	if !profile.Valid() {
		return errors.New("invalid bot profile")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.botProfile = profile
	return nil
}

func (l *Lab) Tick() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.now())
	if l.world != nil {
		l.world.Tick()
	}
}

func (l *Lab) Run(ctx context.Context) {
	t := time.NewTicker(TickPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.Tick()
		}
	}
}

func (l *Lab) start(scenario string) (Snapshot, error) {
	roster, found := l.roster(scenario)
	if !found {
		return Snapshot{}, errors.New("unknown scenario")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.now())
	if l.pending != nil {
		return Snapshot{}, errRoomPending
	}
	w, err := newWorld(l.generation+1, scenario, roster, l.botProfile)
	if err != nil {
		return Snapshot{}, err
	}
	l.generation++
	l.world, l.pending = w, nil
	return w.Snapshot(), nil
}

func (l *Lab) snapshot() (Snapshot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.world == nil {
		return Snapshot{}, ErrNoMatch
	}
	return l.world.Snapshot(), nil
}

func (l *Lab) input(room uint64, in Input) (Snapshot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.world == nil {
		return Snapshot{}, ErrNoMatch
	}
	if room != l.world.room {
		return Snapshot{}, ErrStaleRoom
	}
	if err := l.world.SetInput(in); err != nil && !errors.Is(err, ErrFinished) {
		return Snapshot{}, err
	}
	return l.world.Snapshot(), nil
}

func (l *Lab) Handler(page []byte, authority string) http.Handler {
	mux := http.NewServeMux()
	if l.plan != nil {
		l.registerMatch(mux)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	mux.HandleFunc("POST /api/rooms", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Scenario string `json:"scenario"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		s, err := l.start(req.Scenario)
		if errors.Is(err, errRoomPending) {
			writeError(w, http.StatusConflict, err)
			return
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusCreated, s)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		s, err := l.snapshot()
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeJSON(w, http.StatusOK, s)
	})
	mux.HandleFunc("POST /api/input", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Room uint64 `json:"room"`
			Input
		}
		if !readJSON(w, r, &req) {
			return
		}
		s, err := l.input(req.Room, req.Input)
		if err != nil {
			status := http.StatusConflict
			if errors.Is(err, ErrInvalidInput) {
				status = http.StatusBadRequest
			}
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, s)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		if origin := r.Header.Get("Origin"); r.Host != authority || (origin != "" && origin != "http://"+authority) {
			writeError(w, http.StatusForbidden, errors.New("use the local test URL"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, errors.New("expected application/json"))
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("invalid JSON request"))
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		writeError(w, http.StatusBadRequest, errors.New("expected one JSON value"))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
