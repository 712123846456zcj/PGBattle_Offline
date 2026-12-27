package webhost

import (
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"
)

const (
	casualTicket   = `{"SeasonId":{"LeagueType":"airoyale","PartyType":"squad"},"AvailableModes":["erangel_airoyale"]}`
	officialTicket = `{"SeasonId":{"LeagueType":"official","PartyType":"squad"},"AvailableModes":["erangel"]}`
	readyRPC       = "party@PartyUserApi@RequestReady"
	ticketRPC      = "party@PartyUserApi@ChangePartyMatchingTicket"
)

func TestMatchRosterPopulation(t *testing.T) {
	for _, tc := range []struct {
		name, ticket                                string
		population, casualPopulation, legacyCount   int
		fill, enabled                               bool
		wantPopulation, wantTeammates, wantTeamSize int
	}{
		{"casual/squad", casualTicket, 100, 20, 20, true, true, 20, 3, 4},
		{"official/squad", officialTicket, 100, 20, 20, true, true, 100, 3, 4},
		{"official/duo", `{"SeasonId":{"LeagueType":"official","PartyType":"duo-fpp"}}`, 100, 20, 20, true, true, 100, 1, 2},
		{"official/solo", `{"SeasonId":{"LeagueType":"official","PartyType":"solo"}}`, 100, 20, 20, true, true, 100, 0, 1},
		{"casual/single slot", casualTicket, 100, 1, 20, true, true, 1, 0, 4},
		{"official/single slot", officialTicket, 1, 20, 20, true, true, 1, 0, 4},
		{"casual/partial team", casualTicket, 100, 2, 20, true, true, 2, 1, 4},
		{"casual/no fill", casualTicket, 100, 20, 20, false, true, 20, 0, 4},
		{"casual/bots disabled", casualTicket, 100, 20, 20, true, false, 1, 0, 4},
		{"casual/oversized total", casualTicket, 20, 200, 20, true, true, 100, 3, 4},
		{"legacy/count excludes teammates", officialTicket, 0, 0, 6, true, true, 10, 3, 4},
		{"legacy/cap includes teammates", officialTicket, 0, 0, 150, true, true, 100, 3, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &host{mopts: normalizeMatchOpts(MatchOptions{
				BotsEnabled: tc.enabled, BotsCount: tc.legacyCount, FillTeam: tc.fill,
				Population: tc.population, CasualPopulation: tc.casualPopulation,
			})}
			rec := h.buildMatch(json.RawMessage(tc.ticket))
			if rec.Population != tc.wantPopulation || rec.RealPlayers != 1 || rec.BotsCount != tc.wantPopulation-1 || len(rec.Bots) != rec.BotsCount || rec.TeamSize != tc.wantTeamSize {
				t.Fatalf("roster got population=%d real=%d bots=%d roster size=%d team size=%d; want population=%d, one real player, team size=%d", rec.Population, rec.RealPlayers, rec.BotsCount, len(rec.Bots), rec.TeamSize, tc.wantPopulation, tc.wantTeamSize)
			}
			if tc.ticket == casualTicket && rec.MapName != mapErangelAI {
				t.Fatalf("casual map = %q; want %q", rec.MapName, mapErangelAI)
			}
			used := map[[2]int]bool{{0, 0}: true}
			teammates := 0
			for _, bot := range rec.Bots {
				pos := [2]int{bot.Team, bot.Slot}
				if used[pos] || bot.Team < 0 || bot.Slot < 0 || (bot.Team == 0 && bot.Slot >= rec.TeamSize) || (bot.Team > 0 && bot.Slot >= h.mopts.BotsTeamSize) {
					t.Fatalf("invalid or duplicate slot: %+v", bot)
				}
				used[pos] = true
				if bot.Team == 0 {
					teammates++
				}
			}
			if teammates != tc.wantTeammates {
				t.Fatalf("teammates = %d; want %d", teammates, tc.wantTeammates)
			}
		})
	}
}

func TestCasualQueueDoesNotLaunchPOBG(t *testing.T) {
	for _, offline := range []bool{false, true} {
		name := "no match server"
		if offline {
			name = "POBG fallback enabled"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := &host{mopts: normalizeMatchOpts(MatchOptions{DelayMs: 30, LaunchOffline: offline})}
				h.resultFor(ticketRPC, []json.RawMessage{json.RawMessage(casualTicket)}, "")
				h.resultFor(readyRPC, []json.RawMessage{json.RawMessage(`true`)}, "")
				time.Sleep(time.Second)
				synctest.Wait()
				assertMatchRPCState(t, h, matchMatching)
				assertNoMatchLaunch(t, h)
				h.resultFor(readyRPC, []json.RawMessage{json.RawMessage(`false`)}, "")
				assertMatchRPCState(t, h, matchNone)
				assertNoMatchLaunch(t, h)
			})
		})
	}
}

func TestMatchCancelAndRequeueIgnoreOldCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &host{mopts: normalizeMatchOpts(MatchOptions{DelayMs: 30, LaunchOffline: true})}
		official := json.RawMessage(officialTicket)
		h.opRequestMatch([]json.RawMessage{official})
		staleAttempt := h.mm.attempt
		assertMatchRPCState(t, h, matchMatching)
		h.resultFor(readyRPC, []json.RawMessage{json.RawMessage(`false`)}, "")
		time.Sleep(time.Second)
		synctest.Wait()
		assertMatchRPCState(t, h, matchNone)
		assertNoMatchLaunch(t, h)

		h.opRequestMatch([]json.RawMessage{json.RawMessage(casualTicket)})
		// Model a timer callback that had already started before Stop returned.
		h.finishMatching(staleAttempt, official, true)
		assertMatchRPCState(t, h, matchMatching)
		assertNoMatchLaunch(t, h)
	})
}

func TestMatchTimerUsesQueuedTicket(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &host{mopts: normalizeMatchOpts(MatchOptions{DelayMs: 30, LaunchOffline: true})}
		h.opRequestMatch([]json.RawMessage{json.RawMessage(officialTicket)})
		h.opRequestMatch([]json.RawMessage{json.RawMessage(casualTicket)})
		h.opChangeTicket([]json.RawMessage{json.RawMessage(casualTicket)})
		time.Sleep(time.Second)
		synctest.Wait()
		assertMatchRPCState(t, h, matchGaming)
		if rec := h.lastMatch(); rec == nil || rec.LeagueType != "official" || rec.MapName != "erangel" {
			t.Fatalf("match did not use its original ticket: %+v", rec)
		}
		if cmd := h.cmds.take(); cmd == nil || cmd.Cmd != "offline" || cmd.ModeName != "official" {
			t.Fatalf("explicit POBG fallback missing for non-casual ticket: %+v", cmd)
		}
	})
}

func assertMatchRPCState(t *testing.T, h *host, want int) {
	t.Helper()
	var env struct {
		Result *struct {
			State int `json:"UserMatchState"`
			Delay int `json:"MatchingDelayMs"`
		}
		Error *json.RawMessage
	}
	raw := h.resultFor("GetUserMatchingInfo", nil, "")
	if err := json.Unmarshal(raw, &env); err != nil || env.Error != nil || env.Result == nil || env.Result.State != want || (want == matchNone && env.Result.Delay != 0) {
		t.Fatalf("GetUserMatchingInfo = %s; want state %d", raw, want)
	}
}

func assertNoMatchLaunch(t *testing.T, h *host) {
	t.Helper()
	if rec := h.lastMatch(); rec != nil {
		t.Fatalf("unexpected completed match: %+v", rec)
	}
	if cmd := h.cmds.take(); cmd != nil {
		t.Fatalf("unexpected bridge command: %+v", cmd)
	}
}
