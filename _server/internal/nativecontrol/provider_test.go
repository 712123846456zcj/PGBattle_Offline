package nativecontrol

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"repubg.local/server/internal/webhost"
)

func provisionPlan() webhost.MatchRecord {
	p := webhost.PlanCasualSquad(webhost.MatchOptions{BotsEnabled: true, FillTeam: true, CasualPopulation: 20})
	p.MatchID = "test-casual-room"
	return p
}

func TestProviderCancellationWinsAndIdempotentRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan func(roomReply) bool, 1)
		exited := make(chan struct{}, 1)
		p := newProvider(func(ctx context.Context, _ webhost.MatchRecord, ready func(roomReply) bool, _ func() bool) error {
			started <- ready
			<-ctx.Done()
			exited <- struct{}{}
			return ctx.Err()
		})
		defer p.Close()
		plan := provisionPlan()
		a, err := p.reserve(plan)
		if err != nil {
			t.Fatal(err)
		}
		late := <-started
		dup, err := p.reserve(plan)
		if err != nil || dup != a {
			t.Fatal("retry did not reuse the worker")
		}
		different := plan
		different.PartyType = "squad-fpp"
		if _, err := p.reserve(different); err != errConflict {
			t.Fatal("accepted different plan under the same ID")
		}
		if err := p.release(plan.MatchID); err != nil {
			t.Fatal(err)
		}
		<-exited
		if late(fixtureRoom(plan)) {
			t.Fatal("late worker resurrected cancelled room")
		}
		if _, err := p.reserve(plan); err != errConflict {
			t.Fatal("cancelled ID allocated again")
		}
		plan.MatchID = "delete-before-put"
		if err := p.release(plan.MatchID); err != nil {
			t.Fatal(err)
		}
		if _, err := p.reserve(plan); err != errConflict {
			t.Fatal("delayed PUT ignored cancellation tombstone")
		}
	})
}

func TestProviderWorkerLifetime(t *testing.T) {
	for _, mode := range []string{"launch timeout", "unclaimed expiry", "claimed survives"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				plan := provisionPlan()
				stopped := make(chan struct{})
				p := newProvider(func(ctx context.Context, p webhost.MatchRecord, ready func(roomReply) bool, claim func() bool) error {
					defer close(stopped)
					if mode != "launch timeout" {
						r := fixtureRoom(p)
						r.ExpiresAt = time.Now().Add(3 * time.Second)
						if !ready(r) {
							t.Error("valid readiness rejected")
							return errUnavailable
						}
						if mode == "claimed survives" && !claim() {
							t.Error("valid claim rejected")
						}
					}
					<-ctx.Done()
					return ctx.Err()
				})
				defer p.Close()
				p.launchTTL = 2 * time.Second
				a, err := p.reserve(plan)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "claimed survives" {
					synctest.Wait()
					if err := p.release(plan.MatchID); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(4 * time.Second)
				synctest.Wait()
				select {
				case <-stopped:
					if mode == "claimed survives" {
						t.Fatal("reservation timer or DELETE killed a claimed match")
					}
				default:
					if mode != "claimed survives" {
						t.Fatal("room was not reaped")
					}
				}
				if mode == "launch timeout" {
					select {
					case <-a.wait:
					default:
						t.Fatal("waiter never notified")
					}
				}
			})
		})
	}
}

func TestValidatePlan(t *testing.T) {
	p := provisionPlan()
	if err := validatePlan(p, p.MatchID); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*webhost.MatchRecord){
		"test map":    func(p *webhost.MatchRecord) { p.MapName = "local-test-arena" },
		"too many":    func(p *webhost.MatchRecord) { p.Population = 101 },
		"duplicate":   func(p *webhost.MatchRecord) { p.Bots[1] = p.Bots[0] },
		"player slot": func(p *webhost.MatchRecord) { p.Bots[0].Team, p.Bots[0].Slot = 0, 0 },
	} {
		t.Run(name, func(t *testing.T) {
			p := provisionPlan()
			mutate(&p)
			if validatePlan(p, p.MatchID) == nil {
				t.Fatal("accepted invalid plan")
			}
		})
	}
}

// The test binary is a separate foreground worker, not a shipping game worker.
func TestRoomWorkerFixture(t *testing.T) {
	if os.Args[len(os.Args)-1] != "room-test-child" {
		return
	}
	var req allocationRequest
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil || validatePlan(req.Plan, req.Plan.MatchID) != nil || req.Protocol != protocol {
		os.Exit(2)
	}
	r := fixtureRoom(req.Plan)
	if err := json.NewEncoder(os.Stdout).Encode(workerEvent{Event: "ready", Room: &r}); err != nil {
		os.Exit(3)
	}
	// Hold the stdout stream open, until the supervisor cancels the worker.
	time.Sleep(time.Minute)
	os.Exit(4)
}

func TestRoomHTTPWithActualWorkerProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewProcessProvider(exe, "-test.run=^TestRoomWorkerFixture$", "--", "room-test-child")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	srv := httptest.NewServer(p)
	defer srv.Close()
	c, err := New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	plan := provisionPlan()
	a, err := c.AllocateCasual(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	b, err := c.AllocateCasual(ctx, plan)
	if err != nil || a.Token != b.Token || !a.ExpiresAt.Equal(b.ExpiresAt) {
		t.Fatalf("did not reuse admission: %v", err)
	}
	a.Release()
	if _, err := c.AllocateCasual(ctx, plan); err == nil {
		t.Fatal("cancelled room reused")
	}
}

func TestRoomHTTPRejectsBrowserOrigin(t *testing.T) {
	p := newProvider(nil)
	req := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:28162/v1/rooms/test", nil)
	req.RemoteAddr = "127.0.0.1:28163"
	req.Header.Set("Origin", "http://example.invalid")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	resp := w.Result()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("unexpected response %d %s", resp.StatusCode, b)
	}
}
