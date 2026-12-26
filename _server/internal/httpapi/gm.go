package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"repubg.local/server/internal/gamedata"
	"repubg.local/server/internal/player"
)

// listSaves 列出所有已落盘的玩家存档摘要。
func (a *api) listSaves(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		writeJSON(w, http.StatusOK, map[string]any{"players": []any{}, "note": "player store 未启用"})
		return
	}
	list, err := a.Players.List()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"players": list, "dir": a.Players.Dir()})
}

// getSave 读取单个玩家存档。
func (a *api) getSave(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		http.Error(w, "player store 未启用", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id 必须是正整数"})
		return
	}
	nick := ""
	if acc, err := a.DB.ByID(id); err == nil {
		nick = acc.Nickname
	}
	sv, err := a.Players.Load(id, nick)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sv)
}

// putSave 覆盖写单个玩家存档（GM 页面用）。
func (a *api) putSave(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		http.Error(w, "player store 未启用", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id 必须是正整数"})
		return
	}
	var sv player.Save
	if err := decode(r, &sv); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	sv.AccountID = id
	if sv.Currencies == nil {
		sv.Currencies = map[string]int64{}
	}
	if err := a.Players.Save(&sv); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sv)
}

// postMail 给某账号发一封 GM 邮件（发奖）。
func (a *api) postMail(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		http.Error(w, "player store 未启用", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id 必须是正整数"})
		return
	}
	var m player.Mail
	if err := decode(r, &m); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if m.Title == "" {
		m.Title = "GM 邮件"
	}
	nick := ""
	if acc, err := a.DB.ByID(id); err == nil {
		nick = acc.Nickname
	}
	sv, err := a.Players.AddMail(id, nick, m)
	if err != nil {
		if errors.Is(err, player.ErrBadID) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mailbox": len(sv.Mailbox)})
}

// gamedataStats 返回 ID 索引统计。
func (a *api) gamedataStats(w http.ResponseWriter, r *http.Request) {
	if a.Gamedata == nil {
		writeJSON(w, http.StatusOK, map[string]any{"total": 0, "note": "ID 索引未启用"})
		return
	}
	writeJSON(w, http.StatusOK, a.Gamedata.Stats())
}

// gamedataSearch 检索 ID 表。参数：q（关键词）、kind（item|weapon|crate|currency|workshop）、limit、page。
func (a *api) gamedataSearch(w http.ResponseWriter, r *http.Request) {
	if a.Gamedata == nil {
		writeJSON(w, http.StatusOK, map[string]any{"total": 0, "items": []any{}, "note": "ID 索引未启用"})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, _ := strconv.Atoi(q.Get("page"))
	items, total := a.Gamedata.Query(gamedata.Query{
		Text:  q.Get("q"),
		Kind:  q.Get("kind"),
		Limit: limit,
		Page:  page,
	})
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "page": page, "items": items})
}

// postBroadcastMail 给所有已落盘玩家发同一封邮件（全服邮件）。
func (a *api) postBroadcastMail(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "player store 未启用"})
		return
	}
	var in struct {
		Title  string        `json:"title"`
		Body   string        `json:"body"`
		Items  []player.Item `json:"items"`
		GCoin  int64         `json:"gcoin"`
		Sender string        `json:"sender"`
	}
	if err := decode(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	list, err := a.Players.List()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	sent := 0
	for _, br := range list {
		m := player.Mail{
			Title:  in.Title,
			Body:   in.Body,
			Items:  in.Items,
			GCoin:  in.GCoin,
			Sender: in.Sender,
		}
		if m.Title == "" {
			m.Title = "全服邮件"
		}
		if m.Sender == "" {
			m.Sender = "rePUBG 本地服务器"
		}
		if _, err := a.Players.AddMail(br.AccountID, br.Nickname, m); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "sent": sent})
			return
		}
		sent++
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sent": sent})
}

// gameAction 是 GM 页面的「游戏控制」入口：把动作转成桥命令塞给游戏内页面。
//
//	POST /api/v1/game/action {"action":"offline"}                      → runOfflineMode("pobg")
//	POST /api/v1/game/action {"action":"join","address":"...",...}     → joinToDedicatedServer(...)
//	POST /api/v1/game/action {"action":"scene","sceneName":"Basic"}    → 切场景
//	POST /api/v1/game/action {"action":"standalone"}                   → runStandalone
func (a *api) gameAction(w http.ResponseWriter, r *http.Request) {
	if a.Bridge == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "命令通道未启用（features.web 关闭？）"})
		return
	}
	var in struct {
		Action    string `json:"action"`
		Address   string `json:"address"`
		Key       string `json:"key"`
		ServerIV  string `json:"serverIV"`
		ClientIV  string `json:"clientIV"`
		SessionID string `json:"sessionId"`
		ZkToken   string `json:"zkToken"`
		ModeName  string `json:"modeName"`
		SceneName string `json:"sceneName"`
	}
	if err := decode(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	cmd := map[string]any{"cmd": in.Action}
	switch in.Action {
	case "offline", "standalone", "quit", "returnToTitle":
	case "join":
		if in.Address == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "join 需要 address"})
			return
		}
		cmd["address"] = in.Address
		cmd["key"] = in.Key
		cmd["serverIV"] = in.ServerIV
		cmd["clientIV"] = in.ClientIV
		cmd["sessionId"] = in.SessionID
		cmd["zkToken"] = in.ZkToken
		if in.ModeName != "" {
			cmd["modeName"] = in.ModeName
		}
	case "scene":
		if in.SceneName == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scene 需要 sceneName"})
			return
		}
		cmd["sceneName"] = in.SceneName
	case "":
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 action"})
		return
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "未知 action: " + in.Action})
		return
	}
	seq, err := a.Bridge.Enqueue(cmd)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	a.Log.Infof("GM 下发游戏动作 %s (seq %d)", in.Action, seq)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "seq": seq, "action": in.Action})
}
