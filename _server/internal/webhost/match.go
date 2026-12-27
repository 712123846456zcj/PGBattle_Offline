package webhost

// match.go 是匹配系统 + 人机系统（脱机处理）。
//
// 前端契约（实测自 main.js）：
//
//	点「开始」→ requestMatchEffect：非紧急模式调 party@PartyUserApi@RequestReady(true)，
//	紧急模式调 UserProxyApi@RequestMatch(ticket)；回包 {Result, Error}，Error 非空就抛。
//	→ 之后靠 GetUserMatchingInfo 的 UserMatchState 驱动 UI：
//	     ua = {None:0, Ready:1, Matching:2, Gaming:3, DuelPairing:4}
//	→ 状态变化不会自己轮询，只能由服务端推 Invalidate(domain="client.match") 通知前端重拉。
//
// 休闲匹配需要专用运行端确认；下列计时器路径只保留给旧的非休闲模式。
// 脱机处理：匹配完成（Matching→Gaming）后，把页面推进离线对局：
//   - 仅在 launch_offline=true 且不是休闲模式时下发桥命令 offline（页面 2 秒轮询 /__repubg/cmd → FEToUnrealApi.runOfflineMode("pobg")，
//     该命令只用于显式 POBG 兜底，不代表普通/休闲吃鸡对局）；
//   - 可选 PushStartGame：推送 StartGameConfirmed（7 个位置参数），页面 500ms 后调
//     FEToUnrealApi.joinToDedicatedServer(...)——需要真的有游戏服才能连上。
//
// 人机系统：匹配成功时按配置生成一份人机名单（队伍 / 槽位 / 难度 / 技能值），
// 写入玩家存档 Progress.lastMatch，GM 面板与 /api/v1/game/last-match 都能看到。

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"repubg.local/server/internal/player"
)

const maxMatchPopulation = 100

const (
	matchNone     = 0
	matchReady    = 1
	matchMatching = 2
	matchGaming   = 3
)

// BotMember 是一名补位人机。
type BotMember struct {
	Name       string `json:"name"`
	Team       int    `json:"team"`
	Slot       int    `json:"slot"`
	Difficulty string `json:"difficulty"`
	Skill      int    `json:"skill"`
}

// MatchRecord 是一次已匹配开局的对局记录。
type MatchRecord struct {
	MatchID       string      `json:"matchId"`
	ModeName      string      `json:"modeName"`
	LeagueType    string      `json:"leagueType"`
	PartyType     string      `json:"partyType"`
	MapName       string      `json:"mapName"`
	Region        string      `json:"region"`
	TeamSize      int         `json:"teamSize"`
	BotsCount     int         `json:"botsCount"`
	Population    int         `json:"population"`
	RealPlayers   int         `json:"realPlayers"`
	BotDifficulty string      `json:"botDifficulty"`
	Bots          []BotMember `json:"bots"`
	Delivered     string      `json:"delivered"`
	StartedAt     time.Time   `json:"startedAt"`
}

// matchRuntime 是匹配状态机（受 host.mmu 保护）。
type matchRuntime struct {
	state   int
	since   time.Time
	attempt uint64
	ticket  json.RawMessage // 大厅当前票据；计时器持有排队时的独立快照
	timer   *time.Timer
	cancel  context.CancelFunc // native allocation, independent of legacy timer
	current *MatchRecord
}

// normalizeMatchOpts 给零值补默认（selfcheck / 未配置时也能工作）。
func normalizeMatchOpts(o MatchOptions) MatchOptions {
	// 本地房间硬上限：1 名本地玩家 + 最多 99 名补位成员。
	if o.Population > maxMatchPopulation {
		o.Population = maxMatchPopulation
	}
	if o.CasualPopulation > maxMatchPopulation {
		o.CasualPopulation = maxMatchPopulation
	}
	if o.BotsCount > maxMatchPopulation-1 {
		o.BotsCount = maxMatchPopulation - 1
	}
	if o.DelayMs <= 0 {
		o.DelayMs = 2500
	}
	if o.BotsCount <= 0 {
		o.BotsCount = 20
	}
	if o.BotsTeamSize <= 0 {
		o.BotsTeamSize = 4
	}
	if o.BotDifficulty == "" {
		o.BotDifficulty = "normal"
	}
	if len(o.BotNames) == 0 {
		o.BotNames = []string{"Bot_Spartan", "Bot_Nomad", "Bot_Viper", "Bot_Kestrel", "Bot_Rook"}
	}
	if o.ModeName == "" {
		o.ModeName = "official"
	}
	return o
}

// matchInfoPayload 是 GetUserMatchingInfo 的 Result。
func (h *host) matchInfoPayload() map[string]any {
	h.mmu.Lock()
	defer h.mmu.Unlock()
	delay := 0
	if h.mm.state == matchMatching {
		delay = int(time.Since(h.mm.since).Milliseconds())
	}
	return map[string]any{
		"UserMatchState":  h.mm.state,
		"MatchingDelayMs": delay,
	}
}

// lastMatch 返回最近一次匹配记录（GM / 自检用）。
func (h *host) lastMatch() *MatchRecord {
	h.mmu.Lock()
	defer h.mmu.Unlock()
	return h.mm.current
}

// opChangeTicket 记录玩家当前选的匹配票据（party@PartyUserApi@ChangePartyMatchingTicket）。
func (h *host) opChangeTicket(args []json.RawMessage) json.RawMessage {
	if raw := rawArg(args, 0); len(raw) > 0 && !isJSONBool(raw) && !isJSONNull(raw) {
		h.mmu.Lock()
		h.mm.ticket = append(json.RawMessage(nil), raw...)
		h.mmu.Unlock()
		league, party, _ := parseTicket(raw)
		h.logf("info", "匹配票据已更新 league=%s party=%s", league, party)
		h.markPartyPush()
	}
	return envOKPayload(map[string]any{})
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

func isJSONBool(raw json.RawMessage) bool {
	s := string(bytes.TrimSpace(raw))
	return s == "true" || s == "false"
}

// opRequestMatch 由 RequestMatch(ticket) 或 PartyUserApi@RequestReady(true) 触发。
func (h *host) opRequestMatch(args []json.RawMessage) json.RawMessage {
	var ticket json.RawMessage
	if raw := rawArg(args, 0); len(raw) > 0 && !isJSONBool(raw) && !isJSONNull(raw) {
		ticket = raw
	}
	h.mmu.Lock()
	if len(ticket) == 0 {
		ticket = h.mm.ticket
	}
	if h.mm.state == matchMatching {
		// 重复点开始：继续等待原票据，不重置计时器。
		h.mmu.Unlock()
		return envOKPayload(map[string]any{"Matching": true, "Duplicate": true})
	}
	if h.nativeAdmissionDeliveredLocked() {
		h.mmu.Unlock()
		return envOKPayload(map[string]any{"Matching": false, "Duplicate": true})
	}
	league, party, maps := parseTicket(ticket)
	if league == "" {
		league = h.mopts.ModeName
	}
	var casual *MatchRecord
	if isCasualLeague(league) {
		// The menu's default casual selection need not have sent a ticket yet.
		if len(ticket) == 0 {
			ticket = json.RawMessage(casualSquadTicket)
		}
		plan, err := PlanCasualTicket(h.mopts, ticket)
		if err != nil {
			h.mmu.Unlock()
			return envErrPayload("InvalidMatchingTicket", err.Error())
		}
		casual = &plan
	}
	if len(ticket) > 0 {
		ticket = append(json.RawMessage(nil), ticket...)
		h.mm.ticket = ticket
	}
	if h.mm.timer != nil {
		h.mm.timer.Stop()
		h.mm.timer = nil
	}
	h.mm.state = matchMatching
	h.mm.since = time.Now()
	h.mm.current = nil
	h.mm.attempt++
	attempt := h.mm.attempt
	if casual != nil {
		casual.MatchID = fmt.Sprintf("%s.%d", casual.MatchID, attempt)
		ctx := h.beginCasualLocked(attempt)
		h.mmu.Unlock()
		h.logf("info", "休闲匹配 %s 地图=%s 真人=%d 人机=%d，等待原生运行端就绪", casual.MatchID, casual.MapName, casual.RealPlayers, casual.BotsCount)
		h.invalidate("client.match", "", "")
		if h.casualRuntime != nil {
			go h.allocateCasual(ctx, attempt, ticket, *casual)
		}
		return envOKPayload(map[string]any{"Matching": true})
	}
	// Legacy non-casual flow. Casual never reaches the timer or POBG bridge.
	offline := h.mopts.LaunchOffline
	autoFinish := offline || h.mopts.PushStartGame
	if autoFinish {
		delay := time.Duration(h.mopts.DelayMs) * time.Millisecond
		h.mm.timer = time.AfterFunc(delay, func() { h.finishMatching(attempt, ticket, offline) })
	}
	h.mmu.Unlock()

	if autoFinish {
		h.logf("info", "开始匹配 league=%s party=%s 候选地图=%d 延迟=%dms 后完成",
			league, party, len(maps), h.mopts.DelayMs)
	} else {
		h.logf("info", "开始匹配 league=%s party=%s 候选地图=%d：未配置对局服，保持 Matching 等待 dedicated server",
			league, party, len(maps))
	}
	// 立刻通知前端重拉 GetUserMatchingInfo，UI 才会显示「匹配中」和取消按钮
	h.invalidate("client.match", "", "")
	return envOKPayload(map[string]any{"Matching": true})
}

// opCancelMatch 取消匹配 / 排队。
func (h *host) opCancelMatch() json.RawMessage {
	h.mmu.Lock()
	if h.nativeAdmissionDeliveredLocked() {
		h.mmu.Unlock()
		return envOKPayload(map[string]any{}) // session is no longer a queue entry
	}
	was := h.mm.state
	h.clearMatchLocked()
	h.mmu.Unlock()
	h.logf("info", "取消匹配（原状态 %d）", was)
	if was != matchNone {
		h.invalidate("client.match", "", "")
	}
	return envOKPayload(map[string]any{})
}

// clearMatchLocked retires the attempt before any asynchronous reply can use it.
func (h *host) clearMatchLocked() {
	if h.mm.timer != nil {
		h.mm.timer.Stop()
		h.mm.timer = nil
	}
	if h.mm.cancel != nil {
		h.mm.cancel()
		h.mm.cancel = nil
	}
	h.mm.state = matchNone
	h.mm.since = time.Now()
	h.mm.current = nil
}

// finishMatching 计时器到点：生成对局记录 + 人机名单，通知前端并推进脱机对局。
func (h *host) finishMatching(attempt uint64, ticket json.RawMessage, offline bool) {
	h.mmu.Lock()
	// Stop 不保证已经开始执行的回调退出；旧回调不能完成后来创建的匹配。
	if h.mm.state != matchMatching || h.mm.attempt != attempt || h.mm.cancel != nil || (!offline && !h.mopts.PushStartGame) {
		h.mmu.Unlock()
		return
	}
	rec := h.buildMatch(ticket)
	switch {
	case offline && h.mopts.PushStartGame:
		rec.Delivered = "offline+startgame"
	case offline:
		rec.Delivered = "offline"
	default:
		rec.Delivered = "startgame"
	}
	h.mm.state = matchGaming
	h.mm.since = time.Now()
	h.mm.current = rec
	h.mm.timer = nil
	h.mmu.Unlock()

	h.logf("info", "匹配成功 %s league=%s party=%s 地图=%s 人机=%d（难度 %s）→ Gaming",
		rec.MatchID, rec.LeagueType, rec.PartyType, rec.MapName, rec.BotsCount, rec.BotDifficulty)
	h.recordMatch(rec)
	h.invalidate("client.match", "", "")

	if offline {
		seq := h.cmds.put(&bridgeCmd{
			Cmd:       "offline",
			SessionID: rec.MatchID,
			ModeName:  rec.ModeName,
			Extra:     "match",
		})
		h.logf("info", "已下发桥命令 offline（seq %d，显式配置才进入 POBG）", seq)
	}
	if h.mopts.PushStartGame {
		key := randomHex(16)
		h.push("StartGameConfirmed", "",
			rec.MatchID, rec.ModeName, h.mopts.GameServerAddr,
			map[string]any{"Key": key, "ServerIV": randomHex(8), "ClientIV": randomHex(8)},
			"repubg-local-token-"+rec.MatchID,
			[]any{},
			ticket,
		)
	}
}

// recordMatch 把对局记录写进玩家存档（Progress.lastMatch / matchHistory / matchesPlayed）。
func (h *host) recordMatch(rec *MatchRecord) {
	if h.players == nil {
		return
	}
	rc := *rec
	_, err := h.updateSave(func(sv *player.Save) error {
		if sv.Progress == nil {
			sv.Progress = map[string]any{}
		}
		sv.Progress["lastMatch"] = rc
		played := 0
		if v, ok := sv.Progress["matchesPlayed"].(float64); ok {
			played = int(v)
		}
		sv.Progress["matchesPlayed"] = played + 1
		hist, _ := sv.Progress["matchHistory"].([]any)
		hist = append(hist, map[string]any{
			"matchId":    rc.MatchID,
			"modeName":   rc.ModeName,
			"leagueType": rc.LeagueType,
			"partyType":  rc.PartyType,
			"mapName":    rc.MapName,
			"botCount":   rc.BotsCount,
			"bots":       rc.Bots,
			"startedAt":  rc.StartedAt,
		})
		if len(hist) > 10 {
			hist = hist[len(hist)-10:]
		}
		sv.Progress["matchHistory"] = hist
		return nil
	})
	if err != nil {
		h.logf("warn", "写对局记录失败: %v", err)
	}
}

func isCasualLeague(league string) bool {
	return strings.EqualFold(league, "airoyale")
}

// buildMatch 生成对局记录与人机名单（解析票据里的联赛/队伍/地图）。
func (h *host) buildMatch(ticket json.RawMessage) *MatchRecord {
	league, party, maps := parseTicket(ticket)
	if league == "" {
		league = h.mopts.ModeName
	}
	if party == "" {
		party = "squad"
	}
	if len(maps) == 0 {
		if isCasualLeague(league) {
			maps = []string{mapErangelAI}
		} else {
			maps = allMaps
		}
	}
	teamSize := partyTeamSize(party)
	bt := h.mopts.BotsTeamSize
	if bt <= 0 {
		bt = teamSize
	}
	now := time.Now()
	rec := &MatchRecord{
		MatchID:       fmt.Sprintf("match.%s.%s.%d", league, party, now.UnixMilli()),
		ModeName:      league,
		LeagueType:    league,
		PartyType:     party,
		MapName:       maps[0],
		Region:        "",
		TeamSize:      teamSize,
		BotDifficulty: h.mopts.BotDifficulty,
		StartedAt:     now,
		Bots:          []BotMember{},
		RealPlayers:   1,
	}
	rec.Bots = h.buildBots(teamSize, bt, league)
	rec.BotsCount = len(rec.Bots)
	rec.Population = rec.RealPlayers + rec.BotsCount
	return rec
}

// buildBots 生成补位人机：本地玩家固定坐 team 0 / slot 0，其余槽位按配置填。
func (h *host) buildBots(teamSize, botTeamSize int, league string) []BotMember {
	o := h.mopts
	if !o.BotsEnabled {
		return []BotMember{}
	}
	teammates := 0
	if o.FillTeam {
		teammates = teamSize - 1
	}
	// 旧 count 只统计敌方人机；无论哪种配置，本队补位都计入总上限。
	target := o.Population
	if isCasualLeague(league) && o.CasualPopulation > 0 {
		target = o.CasualPopulation
	}
	budget := min(o.BotsCount, maxMatchPopulation-1-teammates) + teammates
	if target > 0 {
		budget = min(target, maxMatchPopulation) - 1
	}
	teammates = min(teammates, budget)

	type slotPos struct{ team, slot int }
	positions := make([]slotPos, 0, budget)
	for slot := 1; slot <= teammates; slot++ {
		positions = append(positions, slotPos{0, slot})
	}
	for i := 0; i < budget-teammates; i++ {
		positions = append(positions, slotPos{1 + i/botTeamSize, i % botTeamSize})
	}
	base := 50
	switch strings.ToLower(o.BotDifficulty) {
	case "easy":
		base = 25
	case "hard":
		base = 78
	}
	bots := make([]BotMember, 0, len(positions))
	for i, p := range positions {
		name := ""
		if len(o.BotNames) > 0 {
			name = o.BotNames[i%len(o.BotNames)]
			if i >= len(o.BotNames) {
				name = fmt.Sprintf("%s_%d", name, i/len(o.BotNames)+1)
			}
		} else {
			name = fmt.Sprintf("Bot_%02d", i+1)
		}
		skill := base + (i * 7 % 21) - 10
		if skill < 5 {
			skill = 5
		}
		if skill > 99 {
			skill = 99
		}
		bots = append(bots, BotMember{
			Name:       name,
			Team:       p.team,
			Slot:       p.slot,
			Difficulty: o.BotDifficulty,
			Skill:      skill,
		})
	}
	return bots
}

// parseTicket 从匹配票据里取（联赛, 队伍类型, 候选地图）。
// 票据形如 {SeasonId:{LeagueType,PartyType,...}, AvailableModes:[...], AllowCrossplay, ...}。
func parseTicket(raw json.RawMessage) (league, party string, modes []string) {
	if len(raw) == 0 {
		return
	}
	var t struct {
		SeasonId struct {
			LeagueType json.RawMessage `json:"LeagueType"`
			PartyType  json.RawMessage `json:"PartyType"`
		} `json:"SeasonId"`
		AvailableModes []string `json:"AvailableModes"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return
	}
	return textOf(t.SeasonId.LeagueType), textOf(t.SeasonId.PartyType), t.AvailableModes
}

// textOf 把可能是字符串也可能是数字的 JSON 值转成文本。
func textOf(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	if s[0] == '"' {
		var v string
		if json.Unmarshal(raw, &v) == nil {
			return v
		}
		return ""
	}
	return s
}

func partyTeamSize(party string) int {
	p := strings.ToLower(party)
	switch {
	case strings.HasPrefix(p, "solo"):
		return 1
	case strings.HasPrefix(p, "duo"):
		return 2
	}
	return 4
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = byte(time.Now().UnixNano() >> uint(i%8))
		}
	}
	return hex.EncodeToString(b)
}
