package nativecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"repubg.local/server/internal/webhost"
)

func fixturePlan() webhost.MatchRecord {
	return webhost.MatchRecord{MatchID: "match.airoyale.squad.1.1", MapName: "erangel_airoyale", PartyType: "squad", RealPlayers: 1}
}

func fixtureRoom(p webhost.MatchRecord) roomReply {
	return roomReply{Protocol: protocol, State: "ready", MatchID: p.MatchID, MapName: p.MapName, PartyType: p.PartyType,
		Address: "127.0.0.1:26500", SessionID: "test-session", Token: "test-token",
		UDP: webhost.UDPSettings{Key: "key", ServerIV: "server-iv", ClientIV: "client-iv"}, ExpiresAt: time.Now().Add(time.Minute)}
}

func TestOriginOnlyAcceptsNumericLoopback(t *testing.T) {
	for _, s := range []string{"http://127.0.0.1:28162", "http://[::1]:28162/"} {
		if _, err := New(s); err != nil {
			t.Errorf("New(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "https://127.0.0.1:1", "http://localhost:28162", "http://0.0.0.0:28162", "http://192.0.2.1:1", "http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://user:pass@127.0.0.1:1", "http://127.0.0.1:1/api/match", "http://127.0.0.1:1/?", "http://127.0.0.1:1/#x"} {
		if _, err := New(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestAllocateReadyAndReleaseOnce(t *testing.T) {
	p := fixturePlan()
	p.Population, p.BotsCount = 2, 1
	p.Bots = []webhost.BotMember{{Name: "Teammate", Team: 0, Slot: 1}}
	var deleted atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rooms/"+p.MatchID {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch r.Method {
		case http.MethodPut:
			var req allocationRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Protocol != protocol || req.Plan.MatchID != p.MatchID || req.Plan.Population != 2 || len(req.Plan.Bots) != 1 || req.Plan.Bots[0] != p.Bots[0] {
				t.Errorf("invalid roster request: %+v (%v)", req, err)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(fixtureRoom(p))
		case http.MethodDelete:
			deleted.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.AllocateCasual(t.Context(), p)
	if err != nil || a.Address != "127.0.0.1:26500" || a.MatchID != p.MatchID || a.Release == nil {
		t.Fatalf("no admission: %v", err)
	}
	if deleted.Load() != 0 {
		t.Fatal("ready admission was already released")
	}
	a.Release()
	a.Release()
	if deleted.Load() != 1 {
		t.Fatalf("release count %d", deleted.Load())
	}
}

func TestCanceledAllocateReleasesEvenWithoutReply(t *testing.T) {
	p := fixturePlan()
	started := make(chan struct{})
	var released atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			var req allocationRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
				t.Error("provider never saw cancellation")
			}
		case http.MethodDelete:
			if r.URL.Path == "/v1/rooms/"+p.MatchID {
				released.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.AllocateCasual(ctx, p); done <- err }()
	select {
	case <-started:
		cancel()
	case <-ctx.Done():
		t.Fatal("no request")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !released.Load() {
			t.Fatalf("missing cancellation or cleanup: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("allocation did not stop")
	}
}

func TestRejectsUnreadyOrInvalidReplyAndNeverFollowsRedirect(t *testing.T) {
	for _, tc := range []string{"unready", "wrong-build", "wrong-match", "wrong-map", "remote-address", "oversized", "extra-json", "not-found", "redirect"} {
		t.Run(tc, func(t *testing.T) {
			p := fixturePlan()
			var deleted atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/rooms/"+p.MatchID {
					t.Errorf("followed redirect or used reply match ID: %s", r.URL.Path)
					return
				}
				if r.Method == http.MethodDelete {
					deleted.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				a := fixtureRoom(p)
				switch tc {
				case "unready":
					a.State = "loading"
				case "wrong-build":
					a.Protocol = "2019"
				case "wrong-match":
					a.MatchID = "another-room"
				case "wrong-map":
					a.MapName = "local-test-arena"
				case "remote-address":
					a.Address = "192.0.2.1:26500"
				case "oversized":
					fmt.Fprint(w, strings.Repeat(" ", maxReplyBytes+1))
					return
				case "extra-json":
					_ = json.NewEncoder(w).Encode(a)
					fmt.Fprint(w, "{}")
					return
				case "not-found":
					http.NotFound(w, r)
					return
				case "redirect":
					http.Redirect(w, r, "/untrusted", http.StatusTemporaryRedirect)
					return
				}
				_ = json.NewEncoder(w).Encode(a)
			}))
			defer srv.Close()
			c, err := New(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			a, err := c.AllocateCasual(t.Context(), p)
			if err == nil || a.Release != nil || deleted.Load() != 1 {
				t.Fatalf("expected rejection and exact cleanup, err=%v deletes=%d", err, deleted.Load())
			}
		})
	}
}
