package httpapi

// gm_crate.go：GM 侧的卡池 / 发物 / 发币接口（第一版内测 1.0）。
//
//	GET  /api/v1/crates                 卡池列表（每个箱子：id / 售卖项 / 档位数）
//	GET  /api/v1/crates/{id}            某个箱子的概率表（档位概率 + 奖励明细）
//	POST /api/v1/players/{id}/items     直接发物品到背包 {"itemId":"itemdesc.x","count":1}
//	POST /api/v1/players/{id}/currency  直接发货币/BP   {"currencyId":"currencydesc.bp","amount":5000}

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"repubg.local/server/internal/crate"
	"repubg.local/server/internal/player"
)

// listCurrencies 返回官方货币静态表里的 CurrencyId 列表（GM 页发币下拉框用）。
// 数据源：<WebDir>/api/GetCurrencyStaticDatas.json（官方样本，91 种货币）。
func (a *api) listCurrencies(w http.ResponseWriter, r *http.Request) {
	type currencyRow struct {
		CurrencyId   string  `json:"CurrencyId"`
		ValueInGCoin float64 `json:"ValueInGCoin"`
		PreviewCateg string  `json:"PreviewCategory"`
	}
	empty := map[string]any{"count": 0, "currencies": []any{}}
	if a.WebDir == "" {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	path := filepath.Join(a.WebDir, "api", "GetCurrencyStaticDatas.json")
	b, err := os.ReadFile(path)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"count": 0, "currencies": []any{}, "note": err.Error()})
		return
	}
	var rows []currencyRow
	if err := json.Unmarshal(b, &rows); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"count": 0, "currencies": []any{}, "note": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, c := range rows {
		if c.CurrencyId == "" {
			continue
		}
		out = append(out, map[string]any{
			"currencyId":   c.CurrencyId,
			"valueInGCoin": c.ValueInGCoin,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "currencies": out})
}

func (a *api) listCrates(w http.ResponseWriter, r *http.Request) {
	if a.Crates == nil {
		writeJSON(w, http.StatusOK, map[string]any{"count": 0, "crates": []any{}, "note": "卡池概率表未载入"})
		return
	}
	ids := a.Crates.IDs()
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		c := a.Crates.Get(id)
		if c == nil {
			continue
		}
		out = append(out, map[string]any{
			"itemDescId":  c.ItemDescId,
			"salesItemId": c.SalesItemId,
			"slots":       len(c.Items),
			"mainItem":    len(c.MainItem.ItemList),
			"mainItemId":  mainRewardField(c, "id"),
			"mainName":    mainRewardField(c, "name"),
			"mainQuality": mainRewardField(c, "quality"),
			"goldSlots":   len(c.GoldSlots()),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"count": len(out), "crates": out})
}

// mainRewardField 取某箱 MainItem 第一件奖励的 id / name / quality（中文名在 name 里）。
func mainRewardField(c *crate.Crate, field string) string {
	if c == nil || len(c.MainItem.ItemList) == 0 {
		return ""
	}
	r := c.MainItem.ItemList[0]
	switch field {
	case "id":
		return r.ID
	case "name":
		return r.Name
	case "quality":
		return r.Quality
	}
	return ""
}

func (a *api) getCrate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少箱子 id"})
		return
	}
	if a.Crates == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "卡池概率表未载入"})
		return
	}
	c := a.Crates.Get(id)
	if c == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未知箱子 id", "id": id})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"itemDescId":  c.ItemDescId,
		"salesItemId": c.SalesItemId,
		"mainItem":    c.MainItem,
		"dropTable":   a.Crates.DropTable(id),
		"slots":       c.Items,
		"goldSlots":   len(c.GoldSlots()),
	})
}

// ---------- 卡池配置侧边栏：总抽取模式（默认概率 / 全随机金 / 全指定金） ----------

// getCrateMode 读当前 GM 总抽取模式与出金率。
func (a *api) getCrateMode(w http.ResponseWriter, r *http.Request) {
	mode, target, goldRate := crate.DrawModeDefault, "", 0.10
	if a.DrawCtl != nil {
		mode, target, goldRate = a.DrawCtl.DrawMode()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":     crate.NormalizeDrawMode(mode),
		"target":   target,
		"goldRate": goldRate,
		"editable": a.DrawCtl != nil,
		"modes": []map[string]any{
			{"value": crate.DrawModeDefault, "label": "默认概率"},
			{"value": crate.DrawModeRandomGold, "label": "全随机金"},
			{"value": crate.DrawModeSpecific, "label": "全指定金"},
		},
	})
}

// setCrateMode 设置 GM 总抽取模式：{"mode":"default|randomgold|specificgold","target":"itemdesc.x","goldRate":0.1}。
// mode/target/goldRate 落盘到 gm-crate-mode.json（重启保留），改完立刻对 GM 发箱 / 藏匿处购买 / 开箱全部生效；
// 外部直接改该文件也会在下次开箱时热重载（见 webhost.reloadDrawModeIfChanged）。
func (a *api) setCrateMode(w http.ResponseWriter, r *http.Request) {
	if a.DrawCtl == nil {
		writeErr(w, http.StatusServiceUnavailable, "抽取模式通道未初始化")
		return
	}
	var in struct {
		Mode     string   `json:"mode"`
		Target   string   `json:"target"`
		GoldRate *float64 `json:"goldRate"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _, curRate := a.DrawCtl.DrawMode()
	rate := curRate
	if in.GoldRate != nil {
		rate = *in.GoldRate
	}
	if err := a.DrawCtl.SetDrawMode(in.Mode, in.Target, rate); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	mode, target, goldRate := a.DrawCtl.DrawMode()
	a.Log.Infof("GM 设置总抽取模式 mode=%s target=%q goldRate=%.1f%%", mode, target, goldRate*100)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode, "target": target, "goldRate": goldRate})
}

// playerNickname 查账号昵称（查不到给空串）。
func (a *api) playerNickname(id int64) string {
	if a.DB == nil {
		return ""
	}
	if acc, err := a.DB.ByID(id); err == nil {
		return acc.Nickname
	}
	return ""
}

// giveItem 直接往玩家背包塞物品。
func (a *api) giveItem(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		http.Error(w, "player store 未启用", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id 必须是正整数"})
		return
	}
	var in struct {
		ItemID string `json:"itemId"`
		Count  int    `json:"count"`
		Locked bool   `json:"locked"`
	}
	if err := decode(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	in.ItemID = strings.TrimSpace(in.ItemID)
	if in.ItemID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 itemId"})
		return
	}
	if in.Count <= 0 {
		in.Count = 1
	}
	var added player.Item
	sv, err := a.Players.Update(id, a.playerNickname(id), func(sv *player.Save) error {
		added = sv.AddItem(in.ItemID, in.Count, "gm")
		if in.Locked {
			added.Locked = true
		}
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": added, "inventory": len(sv.Inventory)})
}

// giveCurrency 直接改货币余额（delta 模式）。
func (a *api) giveCurrency(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		http.Error(w, "player store 未启用", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id 必须是正整数"})
		return
	}
	var in struct {
		CurrencyID string `json:"currencyId"`
		Amount     int64  `json:"amount"`
		Set        bool   `json:"set"`
	}
	if err := decode(r, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	in.CurrencyID = strings.TrimSpace(in.CurrencyID)
	if in.CurrencyID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 currencyId"})
		return
	}
	var now int64
	sv, err := a.Players.Update(id, a.playerNickname(id), func(sv *player.Save) error {
		if sv.Currencies == nil {
			sv.Currencies = map[string]int64{}
		}
		if in.Set {
			sv.Currencies[in.CurrencyID] = in.Amount
		} else {
			sv.Currencies[in.CurrencyID] += in.Amount
		}
		if sv.Currencies[in.CurrencyID] < 0 {
			sv.Currencies[in.CurrencyID] = 0
		}
		now = sv.Currencies[in.CurrencyID]
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "currencyId": in.CurrencyID, "balance": now, "currencies": sv.Currencies})
}

// ---------- 全皮肤 / 全枪皮（本地直接拥有） ----------

// grantItemRow 是物品静态表里 GM 发全物品需要的两列。
type grantItemRow struct {
	ItemDescId string `json:"ItemDescId"`
	PartDescId string `json:"PartDescId"`
}

var (
	grantOnce sync.Once
	grantRows []grantItemRow
	grantErr  error
)

// grantItemTable 读 <WebDir>/api/GetItemStaticDatasGzipped.gz.b64（base64 → gzip → JSON 数组）。
// 只缓存在包级：一个进程一个 api 实例，WebDir 不变。
func (a *api) grantItemTable() ([]grantItemRow, error) {
	grantOnce.Do(func() {
		if a.WebDir == "" {
			grantErr = errors.New("WebDir 为空")
			return
		}
		path := filepath.Join(a.WebDir, "api", "GetItemStaticDatasGzipped.gz.b64")
		b64, err := os.ReadFile(path)
		if err != nil {
			grantErr = err
			return
		}
		s := strings.TrimSpace(string(b64))
		if i := strings.Index(s, ","); strings.HasPrefix(s, "data:") && i > 0 {
			s = s[i+1:]
		}
		packed, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
		if err != nil {
			grantErr = err
			return
		}
		zr, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			grantErr = err
			return
		}
		defer zr.Close()
		var rows []grantItemRow
		if err := json.NewDecoder(zr).Decode(&rows); err != nil {
			grantErr = err
			return
		}
		out := make([]grantItemRow, 0, len(rows))
		for _, r := range rows {
			if strings.TrimSpace(r.ItemDescId) == "" {
				continue
			}
			out = append(out, r)
		}
		grantRows = out
	})
	return grantRows, grantErr
}

// grantAll 把物品静态表里的全部条目塞进玩家背包（本地直接拥有全部服装 / 枪皮的实现）。
//
//	POST /api/v1/players/{id}/grantall
//	body（可空）：{"skipCrates":true,"skipConsumables":false,"dryRun":false}
//
// 默认跳过 partdesc.crate（箱子 ID 不是可拥有物，塞进背包只会让仓库列表变脏）；
// 已在背包里的 ItemDescId 不会重复添加（幂等）。
func (a *api) grantAll(w http.ResponseWriter, r *http.Request) {
	if a.Players == nil {
		http.Error(w, "player store 未启用", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id 必须是正整数"})
		return
	}
	in := struct {
		SkipCrates      *bool `json:"skipCrates"`
		SkipConsumables bool  `json:"skipConsumables"`
		DryRun          bool  `json:"dryRun"`
	}{}
	if err := decode(r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	skipCrates := true
	if in.SkipCrates != nil {
		skipCrates = *in.SkipCrates
	}
	rows, err := a.grantItemTable()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "物品静态表读取失败: " + err.Error()})
		return
	}
	if in.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dryRun": true, "candidates": len(rows)})
		return
	}
	var added, skipped int
	var sv *player.Save
	sv, err = a.Players.Update(id, a.playerNickname(id), func(sv *player.Save) error {
		have := make(map[string]struct{}, len(sv.Inventory))
		for _, it := range sv.Inventory {
			have[it.ItemID] = struct{}{}
		}
		for _, row := range rows {
			if skipCrates && row.PartDescId == "partdesc.crate" {
				skipped++
				continue
			}
			if in.SkipConsumables && row.PartDescId == "partdesc.consumable" {
				skipped++
				continue
			}
			if _, ok := have[row.ItemDescId]; ok {
				skipped++
				continue
			}
			have[row.ItemDescId] = struct{}{}
			sv.AddItem(row.ItemDescId, 1, "gm-all")
			added++
		}
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"added":     added,
		"skipped":   skipped,
		"inventory": len(sv.Inventory),
	})
}
