// roundd is a foreground worker for the first-party test protocol. It is not
// a roomd native worker and does not implement 2611 game transport.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"repubg.local/server/internal/matchruntime"
	"repubg.local/server/internal/nativecontrol"
	"repubg.local/server/internal/webhost"
)

type ready struct {
	Event     string    `json:"event"`
	Protocol  string    `json:"protocol"`
	MatchID   string    `json:"matchId"`
	Arena     string    `json:"arena"`
	URL       string    `json:"url"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func serveRound(ctx context.Context, ln net.Listener, plan webhost.MatchRecord, profile matchruntime.BotProfile, out io.Writer) error {
	defer ln.Close()
	if err := nativecontrol.ValidateCasualPlan(plan); err != nil {
		return err
	}
	roster := make([]matchruntime.Slot, 1, plan.Population)
	roster[0] = matchruntime.Slot{Name: "You"}
	for _, b := range plan.Bots {
		roster = append(roster, matchruntime.Slot{Name: b.Name, Team: b.Team, Index: b.Slot, AI: true, Skill: b.Skill})
	}
	token := rand.Text()
	expires := time.Now().Add(time.Minute)
	round, err := matchruntime.NewRound(plan.MatchID, token, roster, profile, expires)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: round.Handler(ln.Addr().String()), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- srv.Serve(ln) }()
	defer srv.Close()
	if err := json.NewEncoder(out).Encode(ready{"dev-ready", matchruntime.RoundProtocol, plan.MatchID, "local-test-arena", "http://" + ln.Addr().String(), token, expires}); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { defer close(done); round.Run(ctx) }()
	select {
	case err := <-result:
		cancel()
		<-done
		return err
	case <-done:
		// The round is already closed. Drop idle or partially opened
		// connections instead of waiting for a new request to arrive.
		if err := srv.Close(); err != nil {
			return err
		}
		if err := <-result; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func readPlan(path string, pop int) (webhost.MatchRecord, error) {
	if path == "" {
		return webhost.PlanCasualSquad(webhost.MatchOptions{BotsEnabled: true, FillTeam: true, CasualPopulation: pop}), nil
	}
	var from io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return webhost.MatchRecord{}, err
		}
		defer f.Close()
		from = f
	}
	const max = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(from, max+1))
	if err != nil || len(raw) > max {
		return webhost.MatchRecord{}, errors.New("cannot read plan or plan exceeds 64 KiB")
	}
	var plan webhost.MatchRecord
	if err := json.Unmarshal(raw, &plan); err != nil {
		return plan, fmt.Errorf("invalid MatchRecord: %w", err)
	}
	return plan, nil
}

func main() {
	port := flag.Int("port", 0, "loopback development port (0 chooses a free port)")
	population := flag.Int("population", 20, "generated roster size (5–100, ignored with -plan)")
	planPath := flag.String("plan", "", "optional MatchRecord JSON file, or - for stdin")
	profile := matchruntime.DefaultBotProfile()
	flag.IntVar(&profile.Accuracy, "bot-accuracy", profile.Accuracy, "AI hit probability (0–100)")
	flag.IntVar(&profile.Aggression, "bot-aggression", profile.Aggression, "AI attack intensity (0–100)")
	flag.Parse()
	if *port < 0 || *port > 65535 || (*planPath == "" && (*population < 5 || *population > 100)) || !profile.Valid() {
		log.Fatal("invalid port, population, or bot profile")
	}
	plan, err := readPlan(*planPath, *population)
	if err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(*port))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serveRound(ctx, ln, plan, profile, os.Stdout); err != nil {
		log.Fatal(err)
	}
}
