package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"repubg.local/server/internal/matchruntime"
)

func TestLabHTTP(t *testing.T) {
	const addr = "127.0.0.1:28161"
	lab := matchruntime.NewLab(roster, casualRoom)
	h := lab.Handler(page, addr)
	req := func(method, path, body, host, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	decode := func(w *httptest.ResponseRecorder) matchruntime.Snapshot {
		t.Helper()
		var s matchruntime.Snapshot
		if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if w := req(http.MethodGet, "/", "", addr, "", 200); !strings.Contains(w.Body.String(), "容量 100 人") {
		t.Fatal("test client was not embedded")
	}
	req("GET", "/api/state", "", addr, "", 404)
	req("GET", "/api/state", "", "example.invalid", "", 403)
	req("POST", "/api/rooms", `{"scenario":"duel"}`, addr, "https://example.invalid", 403)
	req("POST", "/api/rooms", `{"scenario":"unknown"}`, addr, "", 400)
	req("POST", "/api/rooms", `{"scenario":"duel"} {}`, addr, "", 400)
	req("POST", "/api/rooms", `{"scenario":"duel","playerCount":500}`, addr, "", 400)

	var last uint64
	for _, tc := range []struct {
		scenario             string
		population, friendly int
	}{{"duel", 2, 0}, {"casual", 20, 3}, {"capacity", 100, 3}} {
		started := decode(req("POST", "/api/rooms", fmt.Sprintf(`{"scenario":%q}`, tc.scenario), addr, "http://"+addr, 201))
		if started.Room <= last || started.Tick != 0 || started.Arena != "local-test-arena" || len(started.Actors) != tc.population {
			t.Fatalf("bad start: %s", tc.scenario)
		}
		humans, friends := 0, 0
		for _, a := range started.Actors {
			if !a.AI {
				humans++
			} else if a.Team == 0 {
				friends++
			}
		}
		if humans != 1 || friends != tc.friendly {
			t.Fatalf("%s: got %d humans and %d friendly AI", tc.scenario, humans, friends)
		}
		if last > 0 {
			req("POST", "/api/input", fmt.Sprintf(`{"room":%d,"seq":2}`, last), addr, "", 409)
		}
		input := fmt.Sprintf(`{"room":%d,"seq":1,"move":{"x":1,"z":0}}`, started.Room)
		ack := decode(req("POST", "/api/input", input, addr, "", 200))
		if ack.Ack != 1 {
			t.Fatalf("input was not acknowledged: %v", ack.Ack)
		}
		req("POST", "/api/input", input, addr, "", 409)
		lab.Tick()
		after := decode(req("GET", "/api/state", "", addr, "", 200))
		if after.Tick != 1 || after.Actors[0].Position == started.Actors[0].Position {
			t.Fatalf("player movement not processed: %s", tc.scenario)
		}
		aiActive := false
		for i, actor := range after.Actors {
			if actor.AI && (actor.Position != started.Actors[i].Position || actor.Tags > 0) {
				aiActive = true
				break
			}
		}
		if !aiActive {
			t.Fatalf("no server-controlled AI activity: %s", tc.scenario)
		}
		last = started.Room
	}
}

func TestCasualTicketHandoff(t *testing.T) {
	const addr = "127.0.0.1:28161"
	lab := matchruntime.NewLab(roster, casualRoom)
	h := lab.Handler(page, addr)
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w.Body.Bytes()
	}
	ticket := `{"ticket":{"SeasonId":{"LeagueType":"airoyale","PartyType":"squad-fpp"}}}`
	request("POST", "/api/match", strings.Replace(ticket, `"squad-fpp"`, `"duo"`, 1), 400)
	request("POST", "/api/match", strings.Replace(ticket, `"SeasonId"`, `"AvailableModes":["miramar"],"SeasonId"`, 1), 400)
	var ready matchruntime.ReadyRoom
	reserve := func() {
		t.Helper()
		if err := json.Unmarshal(request("POST", "/api/match", ticket, 201), &ready); err != nil {
			t.Fatal(err)
		}
		if ready.Room == 0 || ready.MapKey != "erangel_airoyale" || ready.Population != 20 || ready.Party != "squad-fpp" {
			t.Fatalf("bad reservation: %+v", ready)
		}
	}
	reserve()
	request("GET", "/api/match", "", 200)
	request("POST", "/api/match", ticket, 409)
	request("POST", "/api/rooms", `{"scenario":"duel"}`, 409)
	request("GET", "/api/state", "", 404)
	old := fmt.Sprintf(`{"room":%d}`, ready.Room)
	request("POST", "/api/match/cancel", old, 200)
	request("GET", "/api/match", "", 404)
	reserve()
	request("POST", "/api/match/enter", old, 409)
	request("POST", "/api/match/cancel", old, 409)
	current := fmt.Sprintf(`{"room":%d}`, ready.Room)
	var s matchruntime.Snapshot
	if err := json.Unmarshal(request("POST", "/api/match/enter", current, 200), &s); err != nil {
		t.Fatal(err)
	}
	if s.Room != ready.Room || s.MapKey != ready.MapKey || s.Arena != "local-test-arena" || s.Tick != 0 || len(s.Actors) != 20 {
		t.Fatalf("bad room entry: %+v", s)
	}
	request("GET", "/api/match", "", 404)
	lab.Tick()
	if err := json.Unmarshal(request("POST", "/api/match/enter", current, 200), &s); err != nil || s.Tick != 1 {
		t.Fatalf("failed idempotent entry: tick=%d, err=%v", s.Tick, err)
	}
}
