package webhost

import (
	"encoding/json"
	"errors"
	"strings"
)

const casualSquadTicket = `{"SeasonId":{"LeagueType":"airoyale","PartyType":"squad"}}`

// PlanCasualSquad builds the same roster as the lobby for an isolated runtime.
// It never queues a player, changes lobby state, or sends a client bridge call.
func PlanCasualSquad(opts MatchOptions) MatchRecord {
	plan, _ := PlanCasualTicket(opts, json.RawMessage(casualSquadTicket))
	return plan
}

// PlanCasualTicket accepts the lobby ticket format, but supports only the
// casual Erangel queues. Never silently deliver another requested map.
func PlanCasualTicket(opts MatchOptions, ticket json.RawMessage) (MatchRecord, error) {
	league, party, maps := parseTicket(ticket)
	if !isCasualLeague(league) || (party != "squad" && party != "squad-fpp") {
		return MatchRecord{}, errors.New("expected an airoyale squad ticket")
	}
	if len(maps) > 0 && (len(maps) != 1 || !strings.EqualFold(maps[0], mapErangelAI)) {
		return MatchRecord{}, errors.New("casual squads require erangel_airoyale")
	}
	// Canonicalize the accepted keys; the same builder handles the lobby roster.
	canonical, err := json.Marshal(map[string]any{"SeasonId": map[string]string{"LeagueType": "airoyale", "PartyType": party}})
	if err != nil {
		return MatchRecord{}, err
	}
	h := host{mopts: normalizeMatchOpts(opts)}
	return *h.buildMatch(canonical), nil
}
