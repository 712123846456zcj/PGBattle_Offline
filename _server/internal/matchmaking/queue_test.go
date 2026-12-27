package matchmaking

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func makeParty(id string, n int, at time.Time, maps ...string) PartyTicket {
	p := PartyTicket{ID: id, QueuedAt: at, Maps: maps}
	for i := range n {
		p.Members = append(p.Members, fmt.Sprintf("%s-%d", id, i))
	}
	return p
}

func TestCasualPartyFillChoices(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, n := range []int{1, 2, 3, 4} {
		for _, fill := range []CasualFill{FillAI, LeaveEmpty, FillSimulated} {
			policy := QueuePolicy{Mode: Casual, TeamSize: 4, CasualPopulation: 20, CasualHumanLimit: 12, CasualWait: 5 * time.Second, CasualFill: fill}
			got, ok, err := policy.PlanNext([]PartyTicket{makeParty("friends", n, now, "erangel_airoyale")}, n, now)
			if err != nil || !ok || got.Humans != n || !slices.Equal(got.Parties, []string{"friends"}) || got.TimedOut {
				t.Fatalf("party %d fill %d: %+v, %v, %v", n, fill, got, ok, err)
			}
			if got.Bots+got.Simulated+got.Empty != 20-n || (fill == FillAI && got.Bots != 20-n) || (fill == LeaveEmpty && got.Empty != 20-n) || (fill == FillSimulated && got.Simulated != 20-n) {
				t.Fatalf("incorrect fill: %+v", got)
			}
		}
	}
}

func TestCasualCommonMapWholePartyAndTimeout(t *testing.T) {
	now := time.Unix(1000, 0)
	policy := QueuePolicy{Mode: Casual, TeamSize: 4, CasualPopulation: 20, CasualHumanLimit: 6, CasualWait: 5 * time.Second}
	parties := []PartyTicket{
		makeParty("miramar-large", 4, now, "miramar"),
		makeParty("erangel-party", 2, now, "erangel"),
		makeParty("oldest", 3, now.Add(-time.Second), "miramar", "erangel"),
	}
	if _, ok, err := policy.PlanNext(parties, 6, now); ok || err != nil {
		t.Fatalf("should wait for another eligible teammate: %v %v", ok, err)
	}
	got, ok, err := policy.PlanNext(parties, 6, now.Add(4*time.Second))
	if err != nil || !ok || !got.TimedOut || got.Map != "erangel" || got.Humans != 5 || got.Bots != 15 || !slices.Equal(got.Parties, []string{"oldest", "erangel-party"}) {
		t.Fatalf("got %+v, %v, %v", got, ok, err)
	}
}

func TestStandardRealTargetAndDeadline(t *testing.T) {
	now := time.Unix(1000, 0)
	policy := QueuePolicy{Mode: Standard, TeamSize: 4, CasualFill: FillSimulated}
	var parties []PartyTicket
	for i := range 25 {
		parties = append(parties, makeParty(fmt.Sprint(i), 4, now, "erangel"))
	}
	got, ok, err := policy.PlanNext(parties, 1, now)
	if err != nil || !ok || got.Humans != 100 || got.Bots != 0 || got.TimedOut {
		t.Fatalf("full room: %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := policy.PlanNext(parties[:24], 96, now.Add(StandardWait-time.Millisecond)); ok || err != nil {
		t.Fatalf("launched early: %v %v", ok, err)
	}
	got, ok, err = policy.PlanNext(parties[:24], 96, now.Add(StandardWait))
	if err != nil || !ok || got.Humans != 96 || got.Bots != 4 || got.Simulated != 0 || !got.TimedOut {
		t.Fatalf("timeout: %+v, %v, %v", got, ok, err)
	}
}

func TestRejectDuplicatePlayerAcrossParties(t *testing.T) {
	now := time.Unix(1000, 0)
	a, b := makeParty("a", 1, now, "erangel"), makeParty("b", 1, now, "erangel")
	b.Members[0] = a.Members[0]
	if _, _, err := (QueuePolicy{Mode: Standard, TeamSize: 4}).PlanNext([]PartyTicket{a, b}, 2, now); err == nil {
		t.Fatal("double counted a player")
	}
}

func TestStandardFindsFullRoomWithoutSplittingParties(t *testing.T) {
	now := time.Unix(1000, 0)
	policy := QueuePolicy{Mode: Standard, TeamSize: 4}
	var parties []PartyTicket
	var want []string
	for i := range 24 {
		id := fmt.Sprint(i)
		parties = append(parties, makeParty(id, 4, now, "erangel"))
		want = append(want, id)
	}
	parties = append(parties,
		makeParty("trio", 3, now, "erangel"),
		makeParty("duo-a", 2, now, "erangel"),
		makeParty("duo-b", 2, now, "erangel"),
		makeParty("duo-c", 2, now, "erangel"),
	)
	want = append(want, "duo-a", "duo-b")
	got, ok, err := policy.PlanNext(parties, 100, now)
	if err != nil || !ok || got.TimedOut || got.Humans != 100 || got.Bots != 0 || !slices.Equal(got.Parties, want) {
		t.Fatalf("got %+v, %v, %v; want %v", got, ok, err, want)
	}
}

func TestRoomTiesKeepOldestMapPreference(t *testing.T) {
	now := time.Unix(1000, 0)
	policy := QueuePolicy{Mode: Casual, TeamSize: 4, CasualPopulation: 20, CasualHumanLimit: 4}
	parties := []PartyTicket{
		makeParty("miramar-duo", 2, now, "miramar"),
		makeParty("erangel-duo", 2, now, "erangel"),
		makeParty("oldest", 2, now.Add(-time.Second), "erangel", "miramar"),
	}
	got, ok, err := policy.PlanNext(parties, 4, now)
	if err != nil || !ok || got.Map != "erangel" || !slices.Equal(got.Parties, []string{"oldest", "erangel-duo"}) {
		t.Fatalf("got %+v, %v, %v", got, ok, err)
	}
}
