package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"repubg.local/server/internal/matchruntime"
	"repubg.local/server/internal/webhost"
)

func TestRoundWorkerAdmissionAndSimulation(t *testing.T) {
	for _, population := range []int{20, 100} {
		t.Run(fmt.Sprint(population), func(t *testing.T) {
			plan := webhost.PlanCasualSquad(webhost.MatchOptions{BotsEnabled: true, FillTeam: true, CasualPopulation: population})
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			r, w := io.Pipe()
			defer r.Close()
			done := make(chan error, 1)
			go func() { defer w.Close(); done <- serveRound(ctx, ln, plan, matchruntime.DefaultBotProfile(), w) }()
			// Even on failure unblock the ready writer before awaiting the worker.
			defer func() {
				cancel()
				r.Close()
				if err := <-done; err != nil && !t.Failed() {
					t.Error(err)
				}
			}()
			var a ready
			if err := json.NewDecoder(r).Decode(&a); err != nil {
				t.Fatal(err)
			}
			if a.Event != "dev-ready" || a.Protocol != matchruntime.RoundProtocol || a.Arena != "local-test-arena" || a.MatchID != plan.MatchID {
				t.Fatal("wrong worker identity")
			}
			client := &http.Client{Timeout: time.Second}
			do := func(method, path, token, body string, status int) matchruntime.RoundState {
				t.Helper()
				req, err := http.NewRequestWithContext(ctx, method, a.URL+path, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				if body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != status {
					t.Fatalf("%s %s returned %d, want %d", method, path, resp.StatusCode, status)
				}
				var s matchruntime.RoundState
				if status == http.StatusOK {
					if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
						t.Fatal(err)
					}
				}
				return s
			}
			do("POST", "/v1/enter", "wrong-token", "", 401)
			do("GET", "/v1/state", a.Token, "", 409)
			input := fmt.Sprintf(`{"matchId":%q,"seq":1,"move":{"x":1,"z":0},"aim":{"x":50,"z":50},"act":false}`, plan.MatchID)
			do("POST", "/v1/input", a.Token, input, 409)
			time.Sleep(2 * matchruntime.TickPeriod)
			s := do("POST", "/v1/enter", a.Token, "", 200)
			if s.Tick != 0 || s.MapKey != "" || s.MatchID != plan.MatchID || s.Arena != a.Arena || len(s.Actors) != population || s.Actors[0].AI || s.Actors[0].ID != s.Player {
				t.Fatal("incorrect first snapshot")
			}
			allies := 0
			for _, b := range s.Actors[1:] {
				if !b.AI {
					t.Fatal("unexpected human")
				}
				if b.Team == 0 {
					allies++
				}
			}
			if allies != 3 {
				t.Fatalf("allied bots: %d", allies)
			}
			do("POST", "/v1/input", a.Token, strings.Replace(input, plan.MatchID, "old-room", 1), 409)
			ack := do("POST", "/v1/input", a.Token, input, 200)
			if ack.Ack != 1 {
				t.Fatal("input not acknowledged")
			}
			do("POST", "/v1/input", a.Token, input, 409)
			// Poll within a bounded interval under the real server tick loop.
			moved := false
			for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
				state := do("GET", "/v1/state", a.Token, "", 200)
				aiActed := len(state.Pulses) > 0
				for i, b := range state.Actors[1:] {
					if b.Position != s.Actors[i+1].Position || b.Tags > s.Actors[i+1].Tags {
						aiActed = true
						break
					}
				}
				if state.Tick > 0 && state.Actors[0].Position.X > s.Actors[0].Position.X && aiActed {
					moved = true
					break
				}
				time.Sleep(matchruntime.TickPeriod)
			}
			if !moved {
				t.Fatal("authoritative simulation did not advance player and AI")
			}
			retry := do("POST", "/v1/enter", a.Token, "", 200)
			if retry.Tick == 0 || retry.Ack != 1 {
				t.Fatal("retry reset active room")
			}
		})
	}
}
