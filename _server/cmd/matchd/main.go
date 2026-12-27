package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"time"

	"repubg.local/server/internal/matchmaking"
	"repubg.local/server/internal/matchruntime"
	"repubg.local/server/internal/webhost"
)

//go:embed arena.html
var page []byte

func roster(scenario string) ([]matchruntime.Slot, bool) {
	population, humanLimit, fill := 0, 12, true
	switch scenario {
	case "duel":
		population, humanLimit, fill = 2, 2, false
	case "casual":
		population = 20
	case "capacity":
		population, humanLimit = 100, 100
	default:
		return nil, false
	}
	plan, err := planRoom(json.RawMessage(`{"SeasonId":{"LeagueType":"airoyale","PartyType":"squad"}}`), population, humanLimit, fill)
	return plan.Roster, err == nil
}

func casualRoom(ticket json.RawMessage) (matchruntime.RoomPlan, error) {
	return planRoom(ticket, 20, 12, true)
}

func planRoom(ticket json.RawMessage, population, humanLimit int, fill bool) (matchruntime.RoomPlan, error) {
	// The lab admits one local human. Waiting for non-existent opponents is unnecessary.
	now := time.Now()
	policy := matchmaking.Policy{Population: population, HumanLimit: humanLimit, Wait: 5 * time.Second}
	room, ready := policy.Reserve(1, 1, now, now)
	if !ready {
		return matchruntime.RoomPlan{}, errors.New("reservation not available")
	}
	plan, err := webhost.PlanCasualTicket(webhost.MatchOptions{BotsEnabled: true, BotsTeamSize: 4, FillTeam: fill, CasualPopulation: room.Humans + room.Bots}, ticket)
	if err != nil {
		return matchruntime.RoomPlan{}, err
	}
	if plan.BotsCount != room.Bots {
		return matchruntime.RoomPlan{}, errors.New("roster does not match reservation")
	}
	out := make([]matchruntime.Slot, 1, plan.Population)
	out[0] = matchruntime.Slot{Name: "You", Team: 0, Index: 0}
	for _, b := range plan.Bots {
		out = append(out, matchruntime.Slot{Name: b.Name, Team: b.Team, Index: b.Slot, AI: true, Skill: b.Skill})
	}
	return matchruntime.RoomPlan{MapKey: plan.MapName, Party: plan.PartyType, Roster: out}, nil
}

func main() {
	port := flag.Int("port", 28161, "loopback HTTP port (0 selects a free port)")
	profile := matchruntime.DefaultBotProfile()
	flag.IntVar(&profile.Accuracy, "bot-accuracy", profile.Accuracy, "squad bot accuracy, 0–100 percent")
	flag.IntVar(&profile.Aggression, "bot-aggression", profile.Aggression, "squad bot aggression, 0–100 percent")
	flag.Parse()
	lab := matchruntime.NewLab(roster, casualRoom)
	if err := lab.SetBotProfile(profile); err != nil {
		log.Fatal(err)
	}
	if *port < 0 || *port > 65535 {
		log.Fatal("port must be 0–65535")
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go lab.Run(ctx)
	srv := &http.Server{Handler: lab.Handler(page, ln.Addr().String()), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
		}
	}()
	log.Printf("Local match sandbox: http://%s/ (not a 2611 endpoint)", ln.Addr())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		stop()
		log.Fatal(err)
	}
	stop()
	<-done
}
