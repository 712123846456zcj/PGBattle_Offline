// Package matchruntime runs an authoritative local test arena. It does not
// implement the native PUBG client protocol or load native maps.
package matchruntime

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"sort"
	"time"
)

const (
	MaxPlayers = 100
	ArenaSize  = 100
	TickPeriod = 50 * time.Millisecond
	step       = float64(TickPeriod) / float64(time.Second)
	inputTTL   = 10 // ticks
)

var (
	ErrNoMatch      = errors.New("no active room")
	ErrStaleRoom    = errors.New("room has changed")
	ErrStaleInput   = errors.New("input is out of order")
	ErrInvalidInput = errors.New("invalid input")
	ErrFinished     = errors.New("round has ended")
)

type Slot struct {
	Name  string
	Team  int
	Index int
	AI    bool
	Skill int
}

type Point struct {
	X float64 `json:"x"`
	Z float64 `json:"z"`
}

type Actor struct {
	ID       int     `json:"id"`
	Name     string  `json:"name"`
	Team     int     `json:"team"`
	Slot     int     `json:"slot"`
	AI       bool    `json:"ai"`
	Position Point   `json:"position"`
	Health   float64 `json:"health"`
	Tags     int     `json:"tags"`
	Downed   bool    `json:"downed"`
	Revive   float64 `json:"revive"`
}

type Input struct {
	Seq  uint64 `json:"seq"`
	Move Point  `json:"move"`
	Aim  Point  `json:"aim"`
	Act  bool   `json:"act"`
}

type Pulse struct {
	From int  `json:"from"`
	To   int  `json:"to"`
	Tick int  `json:"tick"`
	Miss bool `json:"miss,omitempty"`
}

type Snapshot struct {
	Room       uint64  `json:"room"`
	Scenario   string  `json:"scenario"`
	Arena      string  `json:"arena"`
	MapKey     string  `json:"mapKey,omitempty"`
	Size       int     `json:"size"`
	Tick       int     `json:"tick"`
	Player     int     `json:"player"`
	Ack        uint64  `json:"ack"`
	Actors     []Actor `json:"actors"`
	ZoneRadius float64 `json:"zoneRadius"`
	Finished   bool    `json:"finished"`
	Winner     *int    `json:"winner"`
	Pulses     []Pulse `json:"pulses"`
}

type World struct {
	room        uint64
	scenario    string
	mapKey      string
	actors      []Actor
	skills      []int
	lastPulse   []int
	downUntil   []int
	reviveTicks []int
	rng         *rand.Rand
	botProfile  BotProfile
	pulses      []Pulse
	input       Input
	inputTick   int
	tick        int
	finished    bool
	winner      *int
}

// NewWorld expects the only human in team 0/slot 0. Team and slot numbers
// are carried through from the roster; actor IDs are unique within a room.
func NewWorld(room uint64, scenario string, roster []Slot) (*World, error) {
	return newWorld(room, scenario, roster, DefaultBotProfile())
}

func newWorld(room uint64, scenario string, roster []Slot, profile BotProfile) (*World, error) {
	if !profile.Valid() {
		return nil, errors.New("invalid bot profile")
	}
	if len(roster) < 2 || len(roster) > MaxPlayers || room == 0 {
		return nil, errors.New("room requires two to 100 participants")
	}
	teams := map[int]bool{}
	positions := map[[2]int]bool{}
	humans := 0
	for _, s := range roster {
		pos := [2]int{s.Team, s.Index}
		if positions[pos] || s.Team < 0 || s.Team >= MaxPlayers || s.Index < 0 || s.Index >= MaxPlayers || s.Name == "" {
			return nil, fmt.Errorf("invalid roster slot %v", pos)
		}
		positions[pos] = true
		teams[s.Team] = true
		if !s.AI {
			humans++
			if pos != [2]int{0, 0} {
				return nil, errors.New("player must occupy team 0 slot 0")
			}
		}
	}
	if humans != 1 || len(teams) < 2 {
		return nil, errors.New("room requires one human and at least two teams")
	}
	ordered := slices.Clone(roster)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Team != ordered[j].Team {
			return ordered[i].Team < ordered[j].Team
		}
		return ordered[i].Index < ordered[j].Index
	})
	w := &World{room: room, scenario: scenario, actors: make([]Actor, 0, len(ordered)), skills: make([]int, 0, len(ordered)), lastPulse: make([]int, len(ordered)), downUntil: make([]int, len(ordered)), reviveTicks: make([]int, len(ordered)), rng: rand.New(rand.NewSource(int64(room))), botProfile: profile}
	teamRank := -1
	lastTeam := -1
	for i, s := range ordered {
		if s.Team != lastTeam {
			lastTeam = s.Team
			teamRank++
		}
		angle := math.Pi/2 + 2*math.Pi*float64(teamRank)/float64(len(teams))
		center := Point{50 + 33*math.Cos(angle), 50 + 33*math.Sin(angle)}
		// Slot offsets separate teammates around the team's spawn.
		off := Point{float64(s.Index%10) * 1.3, float64(s.Index/10) * 1.3}
		w.actors = append(w.actors, Actor{ID: i + 1, Name: s.Name, Team: s.Team, Slot: s.Index, AI: s.AI, Position: Point{center.X + off.X, center.Z + off.Z}, Health: 100})
		w.skills = append(w.skills, min(99, max(5, s.Skill)))
		w.lastPulse[i] = -100
	}
	return w, nil
}

func (w *World) SetInput(in Input) error {
	if w.finished {
		return ErrFinished
	}
	if in.Seq == 0 || !validPoint(in.Move, -1, 1) || !validPoint(in.Aim, 0, ArenaSize) {
		return ErrInvalidInput
	}
	if in.Seq <= w.input.Seq {
		return ErrStaleInput
	}
	w.input, w.inputTick = in, w.tick
	return nil
}

func validPoint(p Point, low, high float64) bool {
	return p.X >= low && p.X <= high && p.Z >= low && p.Z <= high
}

func subtract(a, b Point) Point { return Point{a.X - b.X, a.Z - b.Z} }
func length(p Point) float64    { return math.Hypot(p.X, p.Z) }
func unit(p Point) Point {
	if d := length(p); d > 0 {
		return Point{p.X / d, p.Z / d}
	}
	return p
}

func (w *World) radius() float64 {
	return max(8, 72-max(0, float64(w.tick)*step-15)*0.40)
}

func (w *World) nearestEnemy(i int) (idx int, distance float64) {
	idx, distance = -1, math.Inf(1)
	a := w.actors[i]
	for j, b := range w.actors {
		if b.Team == a.Team || b.Health <= 0 || b.Downed {
			continue
		}
		if d := length(subtract(b.Position, a.Position)); d < distance {
			idx, distance = j, d
		}
	}
	return
}

func (w *World) Tick() {
	if w.finished {
		return
	}
	w.tick++
	if n := slices.IndexFunc(w.pulses, func(p Pulse) bool { return w.tick-p.Tick <= 5 }); n >= 0 {
		w.pulses = w.pulses[n:]
	} else {
		w.pulses = w.pulses[:0]
	}
	active := w.tick-w.inputTick <= inputTTL
	zone := w.radius()
	center := Point{50, 50}
	for i := range w.actors {
		a := &w.actors[i]
		if a.Health <= 0 || a.Downed {
			continue
		}
		var move Point
		speed := 9.0
		if a.AI {
			speed = 4.5 + float64(w.skills[i])/40
			enemy, d := w.nearestEnemy(i)
			rescue := w.rescueTarget(i)
			switch {
			case length(subtract(a.Position, center)) > zone-3:
				move = unit(subtract(center, a.Position))
			case rescue >= 0:
				target := w.actors[rescue].Position
				if delta := subtract(target, a.Position); length(delta) > reviveRange {
					move = unit(delta)
				}
			case enemy >= 0 && d > 10:
				move = unit(subtract(w.actors[enemy].Position, a.Position))
			}
		} else if active {
			move = w.input.Move
			if length(move) > 1 {
				move = unit(move)
			}
		}
		a.Position.X = min(float64(ArenaSize), max(0, a.Position.X+move.X*speed*step))
		a.Position.Z = min(float64(ArenaSize), max(0, a.Position.Z+move.Z*speed*step))
		if length(subtract(a.Position, center)) > zone {
			a.Health = max(0, a.Health-10*step)
		}
	}
	// Resolve hits together so the roster order doesn't break simultaneous ties.
	var impacts [MaxPlayers]float64
	for i, a := range w.actors {
		if a.Health <= 0 || a.Downed {
			continue
		}
		enemy := -1
		cooldown, damage := 8, 24.0
		if a.AI {
			if w.rescueTarget(i) >= 0 {
				continue
			}
			cooldown, damage = 24-w.skills[i]/7, 6+float64(w.skills[i])/12
			fireRange := 13.0
			if w.scenario != "duel" {
				cooldown += (100 - w.botProfile.Aggression) / 4
				fireRange = 8 + float64(w.botProfile.Aggression)/12
				if w.botProfile.Aggression == 0 {
					continue
				}
			}
			if j, d := w.nearestEnemy(i); d <= fireRange {
				enemy = j
			}
		} else if active && w.input.Act {
			best := 4.0
			for j, b := range w.actors {
				if b.Team == a.Team || b.Health <= 0 || b.Downed || length(subtract(b.Position, a.Position)) > 19 {
					continue
				}
				if d := length(subtract(b.Position, w.input.Aim)); d < best {
					enemy, best = j, d
				}
			}
		}
		if enemy >= 0 && w.tick-w.lastPulse[i] >= cooldown {
			w.lastPulse[i] = w.tick
			hit := !a.AI || w.scenario == "duel" || w.rng.Intn(100) < w.botProfile.Accuracy
			if hit {
				impacts[enemy] += damage
				w.actors[i].Tags++
			}
			w.pulses = append(w.pulses, Pulse{From: a.ID, To: w.actors[enemy].ID, Tick: w.tick, Miss: !hit})
		}
	}
	w.resolveImpacts(impacts)
	w.reviveTeammates(zone)
	team, contested := -1, false
	for _, a := range w.actors {
		if a.Health <= 0 || a.Downed {
			continue
		}
		if team >= 0 && a.Team != team {
			contested = true
		}
		team = a.Team
	}
	if !contested || w.tick >= 240*int(time.Second/TickPeriod) {
		w.finished = true
		if !contested && team >= 0 {
			w.winner = &team
		}
	}
}

func (w *World) Snapshot() Snapshot {
	var winner *int
	if w.winner != nil {
		team := *w.winner
		winner = &team
	}
	return Snapshot{
		Room: w.room, Scenario: w.scenario, Arena: "local-test-arena", MapKey: w.mapKey, Size: ArenaSize, Tick: w.tick,
		Player: 1, Ack: w.input.Seq, Actors: slices.Clone(w.actors), ZoneRadius: w.radius(),
		Finished: w.finished, Winner: winner, Pulses: append([]Pulse{}, w.pulses...),
	}
}
