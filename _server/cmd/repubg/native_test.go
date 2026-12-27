package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"repubg.local/server/internal/config"
	"repubg.local/server/internal/webhost"
)

func TestConfiguredNativeRoomHandoff(t *testing.T) {
	planSeen := make(chan webhost.MatchRecord, 1)
	releaseReady := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("unexpected provider method %s", r.Method)
			return
		}
		var req struct {
			Protocol string
			Plan     webhost.MatchRecord
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.URL.Path != "/v1/rooms/"+req.Plan.MatchID || req.Protocol != "2611.1.2.11" {
			t.Errorf("bad allocation request (%v)", err)
			http.Error(w, "invalid request", 400)
			return
		}
		select {
		case planSeen <- req.Plan:
		default:
			t.Error("duplicate allocation")
		}
		select {
		case <-releaseReady:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"protocol": req.Protocol, "state": "ready", "matchId": req.Plan.MatchID,
			"mapName": req.Plan.MapName, "partyType": req.Plan.PartyType,
			"address": "127.0.0.1:26500", "sessionId": "integration-room", "token": "test-issued-token",
			"udp":       webhost.UDPSettings{Key: "test-key", ServerIV: "test-s", ClientIV: "test-c"},
			"expiresAt": time.Now().Add(time.Minute),
		})
	}))
	t.Cleanup(provider.Close)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server.json"), fmt.Appendf(nil, `{"match":{"casual_runtime_url":%q}}`, provider.URL), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, _, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := newCasualRuntime(cfg.Match.CasualRuntimeURL)
	if err != nil || rt == nil {
		t.Fatalf("provider config not wired: %v", err)
	}
	lobby := httptest.NewServer(webhost.New(webhost.Options{
		Root: dir, CasualRuntime: rt,
		Match: webhost.MatchOptions{BotsEnabled: true, FillTeam: true, CasualPopulation: 20},
	}))
	t.Cleanup(lobby.Close)
	ws, err := wsProbeDial(lobby.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.conn.Close() })
	if _, err := ws.waitFor(`"ConnectionAccepted"`, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	rpc := func(id int, method, params string) string {
		t.Helper()
		if err := ws.send(fmt.Sprintf(`[%d,{},"UserProxyApi",%q%s]`, id, method, params)); err != nil {
			t.Fatal(err)
		}
		txt, err := ws.waitFor(fmt.Sprintf(`[-%d,`, id), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(txt, `"Error":null`) {
			t.Fatalf("RPC rejected %s: %s", method, txt)
		}
		return txt
	}
	rpc(10000, "party@PartyUserApi@ChangePartyMatchingTicket", `,{"SeasonId":{"LeagueType":"airoyale","PartyType":"squad-fpp"}}`)
	rpc(10001, "party@PartyUserApi@RequestReady", `,true`)
	select {
	case p := <-planSeen:
		teammates := 0
		for _, b := range p.Bots {
			if b.Team == 0 {
				teammates++
			}
		}
		if p.RealPlayers != 1 || p.Population != 20 || len(p.Bots) != 19 || teammates != 3 || p.MapName != "erangel_airoyale" || p.PartyType != "squad-fpp" {
			t.Fatalf("wrong plan: %+v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no provider request")
	}
	if txt := rpc(10002, "GetUserMatchingInfo", ""); !strings.Contains(txt, `"UserMatchState":2`) {
		t.Fatalf("not awaiting provider: %s", txt)
	}
	close(releaseReady)
	txt, err := ws.waitFor(`"StartGameConfirmed"`, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var frame []json.RawMessage
	if err := json.Unmarshal([]byte(txt), &frame); err != nil || len(frame) != 11 || string(frame[4]) != `"integration-room"` || string(frame[6]) != `"127.0.0.1:26500"` || string(frame[8]) != `"test-issued-token"` {
		t.Fatal("lobby did not forward provider-issued admission")
	}
	if txt := rpc(10003, "GetUserMatchingInfo", ""); !strings.Contains(txt, `"UserMatchState":3`) {
		t.Fatalf("not delivered: %s", txt)
	}
}
