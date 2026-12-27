package webhost

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

type casualRuntimeFunc func(context.Context, MatchRecord) (CasualAdmission, error)

func (f casualRuntimeFunc) AllocateCasual(ctx context.Context, plan MatchRecord) (CasualAdmission, error) {
	return f(ctx, plan)
}

func newCasualTestHost(rt CasualRuntime) *host {
	return &host{casualRuntime: rt, mopts: normalizeMatchOpts(MatchOptions{
		DelayMs: 2500, LaunchOffline: true, PushStartGame: true,
		GameServerAddr: "127.0.0.1:28161", // legacy flags must not select the HTTP arena
		BotsEnabled:    true, FillTeam: true, CasualPopulation: 20,
	})}
}

func queueTestCasual(h *host) {
	h.resultFor(ticketRPC, []json.RawMessage{json.RawMessage(casualTicket)}, "")
	h.resultFor(readyRPC, []json.RawMessage{json.RawMessage(`true`)}, "")
}

func testAdmission(p MatchRecord, release func()) CasualAdmission {
	return CasualAdmission{
		MatchID: p.MatchID, MapName: p.MapName, PartyType: p.PartyType,
		Address: "127.0.0.1:26500", SessionID: "fixture-session", Token: "fixture-token",
		UDP:       UDPSettings{Key: "fixture-key", ServerIV: "fixture-server", ClientIV: "fixture-client"},
		ExpiresAt: time.Now().Add(time.Minute), Release: release,
	}
}

// Capture the wire pushes without launching a real client. Read the captured
// slice only after synctest.Wait, which synchronizes with the reader goroutine.
func captureConfirmations(t *testing.T, h *host) (*wsConn, *[][]json.RawMessage) {
	t.Helper()
	server, peer := net.Pipe()
	c := &wsConn{conn: server}
	h.addConn(c)
	t.Cleanup(func() { server.Close(); peer.Close() })
	var confirmations [][]json.RawMessage
	go func() {
		for {
			var b [2]byte
			if _, err := io.ReadFull(peer, b[:]); err != nil {
				return
			}
			n := int(b[1])
			switch n {
			case 126:
				if _, err := io.ReadFull(peer, b[:]); err != nil {
					return
				}
				n = int(binary.BigEndian.Uint16(b[:]))
			case 127:
				t.Error("unexpected large fixture frame")
				return
			}
			p := make([]byte, n)
			if _, err := io.ReadFull(peer, p); err != nil {
				return
			}
			var a []json.RawMessage
			if err := json.Unmarshal(p, &a); err != nil || len(a) < 4 {
				t.Errorf("invalid push: %s", p)
				return
			}
			if string(a[3]) == `"StartGameConfirmed"` {
				confirmations = append(confirmations, a[4:])
			}
		}
	}()
	return c, &confirmations
}

type testCasualRequest struct {
	plan  MatchRecord
	ctx   context.Context
	reply chan CasualAdmission
}

func controlledCasualRuntime() (CasualRuntime, <-chan testCasualRequest) {
	requests := make(chan testCasualRequest, 4)
	return casualRuntimeFunc(func(ctx context.Context, p MatchRecord) (CasualAdmission, error) {
		r := testCasualRequest{p, ctx, make(chan CasualAdmission, 1)}
		requests <- r
		return <-r.reply, nil // model a reply already in flight during cancel
	}), requests
}

func TestCasualAllocatesImmediatelyAndWaitsForNativeReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt, requests := controlledCasualRuntime()
		h := newCasualTestHost(rt)
		c, confirms := captureConfirmations(t, h)
		start := time.Now()
		queueTestCasual(h)
		synctest.Wait()
		if len(requests) != 1 {
			t.Fatal("expected one immediate allocation")
		}
		r := <-requests
		defer close(r.reply)
		p := r.plan
		mates := 0
		for _, b := range p.Bots {
			if b.Team == 0 {
				mates++
			}
		}
		if time.Now() != start || p.MapName != mapErangelAI || p.Population != 20 || p.RealPlayers != 1 || len(p.Bots) != 19 || mates != 3 {
			t.Fatalf("unexpected roster or wait: %+v", p)
		}
		time.Sleep(3 * time.Second)
		h.resultFor(readyRPC, []json.RawMessage{json.RawMessage(`true`)}, "")
		synctest.Wait()
		assertMatchRPCState(t, h, matchMatching)
		assertNoMatchLaunch(t, h)
		if len(requests) != 0 || len(*confirms) != 0 {
			t.Fatal("duplicate allocation or early success")
		}
		a := testAdmission(p, func() { t.Error("delivered room released") })
		r.reply <- a
		synctest.Wait()
		assertMatchRPCState(t, h, matchGaming)
		if len(*confirms) != 1 || len((*confirms)[0]) != 7 {
			t.Fatalf("confirmation count/arity: %v", *confirms)
		}
		want := []any{a.SessionID, "airoyale", a.Address, a.UDP, a.Token, []any{}, json.RawMessage(casualTicket)}
		for i, v := range want {
			if string((*confirms)[0][i]) != string(mustJSON(v)) {
				t.Fatalf("incorrect confirmation parameter %d", i)
			}
		}
		if rec := h.lastMatch(); rec == nil || rec.Delivered != "native-startgame" || h.cmds.take() != nil {
			t.Fatal("ready admission was not committed correctly")
		}
		h.resultFor(readyRPC, []json.RawMessage{json.RawMessage(`false`)}, "")
		queueTestCasual(h)
		synctest.Wait()
		assertMatchRPCState(t, h, matchGaming)
		if len(requests) != 0 || len(*confirms) != 1 {
			t.Fatal("already delivered session could be requeued on the same connection")
		}
		h.delConn(c)
		assertMatchRPCState(t, h, matchNone)
	})
}

func TestCasualAbandonedAdmissionCannotTouchRequeue(t *testing.T) {
	for _, reason := range []string{"cancel", "timeout", "disconnect"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt, requests := controlledCasualRuntime()
				h := newCasualTestHost(rt)
				c, confirms := captureConfirmations(t, h)
				queueTestCasual(h)
				old := <-requests
				defer close(old.reply)
				switch reason {
				case "timeout":
					time.Sleep(casualAllocationTimeout)
				case "disconnect":
					h.delConn(c)
					_, confirms = captureConfirmations(t, h)
				case "cancel":
					h.resultFor(readyRPC, []json.RawMessage{json.RawMessage(`false`)}, "")
				}
				synctest.Wait()
				assertMatchRPCState(t, h, matchNone)
				if old.ctx.Err() == nil {
					t.Error("old allocation context still active")
				}
				queueTestCasual(h)
				next := <-requests
				defer close(next.reply)
				released := make(chan struct{}, 1)
				old.reply <- testAdmission(old.plan, func() { released <- struct{}{} })
				synctest.Wait()
				assertMatchRPCState(t, h, matchMatching)
				assertNoMatchLaunch(t, h)
				if len(released) != 1 || len(*confirms) != 0 || old.plan.MatchID == next.plan.MatchID {
					t.Error("stale allocation leaked, was delivered, or reused an ID")
				}
				next.reply <- testAdmission(next.plan, func() { t.Error("delivered room released") })
				synctest.Wait()
				assertMatchRPCState(t, h, matchGaming)
				if len(*confirms) != 1 {
					t.Fatal("new allocation wasn't delivered exactly once")
				}
			})
		})
	}
}

func TestCasualRejectsUnusableAdmission(t *testing.T) {
	for _, reason := range []string{"wrong room", "wrong map", "expired", "http endpoint", "runtime error", "no client", "failed write"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				released := make(chan struct{}, 1)
				h := newCasualTestHost(casualRuntimeFunc(func(_ context.Context, p MatchRecord) (CasualAdmission, error) {
					a := testAdmission(p, func() { released <- struct{}{} })
					switch reason {
					case "wrong room":
						a.MatchID = "old-attempt"
					case "wrong map":
						a.MapName = "erangel"
					case "expired":
						a.ExpiresAt = time.Now()
					case "http endpoint":
						a.Address = "http://127.0.0.1:28161/api/match"
					case "runtime error":
						return a, errors.New("runtime unavailable")
					}
					return a, nil
				}))
				var noFrames [][]json.RawMessage
				confirms := &noFrames
				if reason != "no client" {
					var c *wsConn
					c, confirms = captureConfirmations(t, h)
					if reason == "failed write" {
						c.conn.Close()
					}
				}
				queueTestCasual(h)
				synctest.Wait()
				assertMatchRPCState(t, h, matchNone)
				assertNoMatchLaunch(t, h)
				if len(released) != 1 || len(*confirms) != 0 {
					t.Fatal("unusable admission delivered or leaked")
				}
			})
		})
	}
}

func TestCasualNoNativeRuntimeIgnoresLegacyFlags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCasualTestHost(nil)
		_, confirms := captureConfirmations(t, h)
		queueTestCasual(h)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		assertMatchRPCState(t, h, matchMatching)
		time.Sleep(casualAllocationTimeout)
		synctest.Wait()
		assertMatchRPCState(t, h, matchNone)
		assertNoMatchLaunch(t, h)
		if len(*confirms) != 0 {
			t.Fatal("legacy flags launched casual")
		}
	})
}
