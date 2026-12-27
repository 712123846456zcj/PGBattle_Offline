package nativecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"repubg.local/server/internal/webhost"
)

const (
	maxPlanBytes = 64 << 10
	maxTracked   = 256
	maxRooms     = 4
)

var (
	errConflict    = errors.New("match ID retired or already used for another plan")
	errUnavailable = errors.New("room unavailable")
)

// Runner owns the lifetime of a game room. Returning means the room stopped.
// ready is called once after the worker can accept admission; claimed is
// called only after the game worker accepts the local player.
type runner func(ctx context.Context, p webhost.MatchRecord, ready func(roomReply) bool, claimed func() bool) error

type reservation struct {
	plan        *webhost.MatchRecord
	wait        chan struct{}
	cancel      context.CancelFunc
	timer       *time.Timer
	reply       *roomReply
	claimed     bool
	retired     time.Time
	launchUntil time.Time
	running     bool
}

// Provider implements the runtime-side control API. It never creates game
// admission data and cannot report a ready room without its worker.
type Provider struct {
	mu                                sync.Mutex
	rooms                             map[string]*reservation
	active                            int
	closed                            bool
	wg                                sync.WaitGroup
	run                               runner
	now                               func() time.Time
	launchTTL, maxLease, tombstoneTTL time.Duration
}

func newProvider(run runner) *Provider {
	return &Provider{rooms: make(map[string]*reservation), run: run, now: time.Now,
		launchTTL: 25 * time.Second, maxLease: time.Minute, tombstoneTTL: time.Minute}
}

func (p *Provider) pruneLocked(now time.Time) {
	for id, a := range p.rooms {
		if !a.running && !a.retired.IsZero() && !now.Before(a.retired) {
			delete(p.rooms, id)
		}
	}
}

func (p *Provider) reserve(want webhost.MatchRecord) (*reservation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errUnavailable
	}
	now := p.now()
	p.pruneLocked(now)
	if a := p.rooms[want.MatchID]; a != nil {
		if a.plan == nil || a.claimed || !a.retired.IsZero() || !reflect.DeepEqual(*a.plan, want) {
			return nil, errConflict
		}
		return a, nil
	}
	if len(p.rooms) >= maxTracked || p.active >= maxRooms {
		return nil, errUnavailable
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &reservation{plan: &want, wait: make(chan struct{}), cancel: cancel, running: true, launchUntil: now.Add(p.launchTTL)}
	p.rooms[want.MatchID] = a
	p.active++
	a.timer = time.AfterFunc(p.launchTTL, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if a.reply == nil {
			p.retireLocked(a)
		}
	})
	p.wg.Go(func() {
		defer func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.retireLocked(a)
			a.running = false
			p.active--
		}()
		p.run(ctx, want, func(reply roomReply) bool { return p.markReady(a, reply) }, func() bool { return p.markClaimed(a) })
	})
	return a, nil
}

func (p *Provider) retireLocked(a *reservation) {
	if !a.retired.IsZero() {
		return
	}
	a.retired = p.now().Add(p.tombstoneTTL)
	if a.timer != nil {
		a.timer.Stop()
	}
	if a.cancel != nil {
		a.cancel()
	}
	if a.wait != nil && a.reply == nil {
		close(a.wait)
	}
}

func (p *Provider) markReady(a *reservation, reply roomReply) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	want := a.plan
	if !a.retired.IsZero() || !now.Before(a.launchUntil) || a.reply != nil || reply.Protocol != protocol || reply.State != "ready" ||
		reply.MatchID != want.MatchID || reply.MapName != want.MapName || reply.PartyType != want.PartyType || !loopbackEndpoint(reply.Address) ||
		strings.TrimSpace(reply.SessionID) == "" || strings.TrimSpace(reply.Token) == "" || strings.TrimSpace(reply.UDP.Key) == "" ||
		strings.TrimSpace(reply.UDP.ServerIV) == "" || strings.TrimSpace(reply.UDP.ClientIV) == "" ||
		!reply.ExpiresAt.After(now.Add(time.Second)) || reply.ExpiresAt.After(now.Add(p.maxLease)) {
		return false
	}
	a.timer.Stop()
	a.reply = &reply
	a.timer = time.AfterFunc(reply.ExpiresAt.Sub(now), func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if !a.claimed {
			p.retireLocked(a)
		}
	})
	close(a.wait)
	return true
}

func (p *Provider) markClaimed(a *reservation) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a.reply == nil || !a.retired.IsZero() || a.claimed || !p.now().Before(a.reply.ExpiresAt) {
		return false
	}
	a.claimed = true
	a.timer.Stop()
	return true
}

func (p *Provider) release(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.pruneLocked(now)
	if a := p.rooms[id]; a != nil {
		// Once the worker actually admitted the player this is no longer an unclaimed reservation.
		if !a.claimed {
			p.retireLocked(a)
		}
		return nil
	}
	if p.closed || len(p.rooms) >= maxTracked {
		return errUnavailable
	}
	p.rooms[id] = &reservation{retired: now.Add(p.tombstoneTTL)}
	return nil
}

// Close stops all room workers and waits for them to exit.
func (p *Provider) Close() {
	p.mu.Lock()
	p.closed = true
	for _, a := range p.rooms {
		p.retireLocked(a)
	}
	p.mu.Unlock()
	p.wg.Wait()
}

// ValidateCasualPlan checks the shared lobby roster format, independently of
// the runtime or transport that will consume it.
func ValidateCasualPlan(p webhost.MatchRecord) error {
	if !matchIDPattern.MatchString(p.MatchID) {
		return errors.New("invalid match ID")
	}
	return validatePlan(p, p.MatchID)
}

func validatePlan(p webhost.MatchRecord, id string) error {
	if p.MatchID != id || p.MapName != "erangel_airoyale" || p.ModeName != "airoyale" || p.LeagueType != "airoyale" ||
		(p.PartyType != "squad" && p.PartyType != "squad-fpp") || p.TeamSize != 4 {
		return errors.New("expected a casual Erangel squad plan")
	}
	if p.RealPlayers != 1 || p.Population != p.BotsCount+1 || p.Population < 1 || p.Population > 100 || p.BotsCount != len(p.Bots) {
		return errors.New("inconsistent population")
	}
	used := map[[2]int]bool{{0, 0}: true}
	for _, b := range p.Bots {
		pos := [2]int{b.Team, b.Slot}
		if used[pos] || b.Team < 0 || b.Team >= 100 || b.Slot < 0 || b.Slot >= p.TeamSize || b.Skill < 0 || b.Skill > 100 || strings.TrimSpace(b.Name) == "" {
			return errors.New("invalid bot slot")
		}
		used[pos] = true
	}
	return nil
}

func localControl(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback() && loopbackEndpoint(r.Host) && r.Header.Get("Origin") == ""
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !localControl(r) {
		http.Error(w, "local control only", http.StatusForbidden)
		return
	}
	id, ok := strings.CutPrefix(r.URL.Path, "/v1/rooms/")
	if !ok || !matchIDPattern.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodDelete:
		if err := p.release(id); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPut:
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
			return
		}
		var req allocationRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPlanBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF || req.Protocol != protocol {
			http.Error(w, "invalid allocation request", http.StatusBadRequest)
			return
		}
		if err := validatePlan(req.Plan, id); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a, err := p.reserve(req.Plan)
		if err != nil {
			status := http.StatusServiceUnavailable
			if errors.Is(err, errConflict) {
				status = http.StatusConflict
			}
			http.Error(w, err.Error(), status)
			return
		}
		select {
		case <-r.Context().Done():
			return // caller may retry the same pending allocation
		case <-a.wait:
		}
		p.mu.Lock()
		reply := a.reply
		usable := reply != nil && !a.claimed && a.retired.IsZero() && p.now().Add(time.Second).Before(reply.ExpiresAt)
		p.mu.Unlock()
		if !usable {
			http.Error(w, errUnavailable.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(reply)
	default:
		w.Header().Set("Allow", fmt.Sprintf("%s, %s", http.MethodPut, http.MethodDelete))
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
