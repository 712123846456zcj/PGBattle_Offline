package webhost

// party.go 构造并推送 PartyDataViewChanged —— 大厅主区渲染的开关。
//
// 为什么必须有这条推送：前端大厅主区的渲染条件（main.js 2053592 / 2054207）是
//
//	$isNormalMatchAvailable() && $selectedTicket()
//
// 其中 $selectedTicket = partyData.Ticket（main.js 93468 选择器 Z0）。partyData 只在
// 收到 void call `PartyDataViewChanged` 时才写入（main.js 3377795 → 3284695
// updatePartyData$ → dispatch eo.yt({partyData})）。没有这条推送时：
//
//   - <normal-match-setting> 组件被 *ngIf 跳过 → 大厅主区整块空白（只剩 teammate-suggestion）
//   - renderPartyCharacters 的 PartyUsers 为空 → 3D 角色 LobbyCharacter 也不会创建
//
// 参数表（main.js 4517383）：PartyDataViewChanged:["partyDataView","showSystemMessage"]。
//
// partyDataView 的消费点（逐条从 main.js 核实）：
//
//	PartyId / PartyLeaderId / PartyUsers[].UserState.AccountId  → 是否在队伍（length>1）
//	PartyUsers[].UserState.PlayerStatus.{OnlineStatus,GroupStatus,MatchingStatus,PresenceStatus}
//	    枚举：OnlineStatus Offline0/OutGame1/InGame2/Standalone4
//	          GroupStatus  SoloParty0/Party1/Custom2
//	          MatchingStatus NotMatching0/Matching1
//	          PresenceStatus Lobby0/InMenu1/Away2
//	PartyUsers[].UserState.{Nickname,Origin,OriginType,PlayerNetId,LastOnlineTime}
//	PartyUsers[].UserState.ClanData.{ClanId,ClanName,ClanTag,ClanLevel,ClanplateId}
//	PartyUsers[].UserState.RankedModeData.{DisplayNameTagDisabled,RankPointTitle,PreviousSeasonRankPointTitle}
//	PartyUsers[].UserState.PlayerCard（完整 PlayerCard，供组队名片选择器）
//	PartyUsers[].EquipItemDatas[]（→ kg 类 main.js 2039437：找 FACE/HAIR/MAKEUP，
//	      找不到就用默认脸；outfit 里每件取 GameItemId/BaseGameItemId/GameEffectItemId 发给原生）
//	Ticket（= 匹配票据；前端 ji.MZ({ticket}) 与 selectedTicket 都读它）
//	CompetitiveInvalidReasons

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"repubg.local/server/internal/player"
)

// ---------- 物品静态表（只需要大厅渲染的三列） ----------

type itemStatic struct {
	PartDescId     string
	GameItemId     string
	BaseGameItemId string
	Quality        int
	// Progress 渐进武器升级规格（ProgressiveWeaponDetails.ItemProgressSpec）。
	// 升阶页要读 Requirements（聚合物/图纸），没有它前端连「升阶」按钮都不出。
	Progress *itemProgressSpec
}

type itemStaticFile struct {
	ItemDescId     string  `json:"ItemDescId"`
	PartDescId     string  `json:"PartDescId"`
	GameItemId     *string `json:"GameItemId"`
	BaseGameItemId *string `json:"BaseGameItemId"`
	Quality        int     `json:"Quality"`
	// 竞争者（contender）外观：工坊「竞争者」页 updateContenderPreview 会拿
	// PreviewSkinSetId 去 skinDescList 里找 SetId 相同的脸型/发型/妆容描述
	// （chunk 3142 + main.js 模块 50061 F1），缺了会 TypeError 'M.Gender'。
	ContenderDetails *struct {
		ContenderProgressSpec *struct {
			PreviewSkinSetId  string `json:"PreviewSkinSetId"`
			PreviewHairDescId string `json:"PreviewHairDescId"`
		} `json:"ContenderProgressSpec"`
	} `json:"ContenderDetails"`
	// 渐进武器（黑货市场升阶）：Data 是 "1".."10" 的档位表，每档带 Requirements。
	ProgressiveWeaponDetails *struct {
		ItemProgressSpec *itemProgressSpec `json:"ItemProgressSpec"`
	} `json:"ProgressiveWeaponDetails"`
}

// contenderSkin 一条竞争者外观集合（SetId + 预览发型 desc Id）。
type contenderSkin struct {
	SetId  string
	HairId string
}

// itemStaticOf 查物品静态表（首次调用时懒加载 <root>/api/GetItemStaticDatasGzipped.gz.b64）。
func (h *host) itemStaticOf(itemDescID string) itemStatic {
	h.istaticOnce.Do(h.loadItemStatic)
	h.imu.RLock()
	defer h.imu.RUnlock()
	return h.istatic[itemDescID]
}

func (h *host) loadItemStatic() {
	h.imu.Lock()
	defer h.imu.Unlock()
	if h.istatic != nil {
		return
	}
	h.istatic = map[string]itemStatic{}
	path := filepath.Join(h.root, "api", "GetItemStaticDatasGzipped.gz.b64")
	b64, err := os.ReadFile(path)
	if err != nil {
		h.logf("warn", "物品静态表读取失败: %v（大厅装备外观将只有 PartDescId）", err)
		return
	}
	s := strings.TrimSpace(string(b64))
	if i := strings.Index(s, ","); strings.HasPrefix(s, "data:") && i > 0 {
		s = s[i+1:]
	}
	packed, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		h.logf("warn", "物品静态表 base64 解码失败: %v", err)
		return
	}
	zr, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		h.logf("warn", "物品静态表 gzip 解压失败: %v", err)
		return
	}
	defer zr.Close()
	var rows []itemStaticFile
	if err := json.NewDecoder(zr).Decode(&rows); err != nil {
		h.logf("warn", "物品静态表 JSON 解析失败: %v", err)
		return
	}
	for _, r := range rows {
		st := itemStatic{PartDescId: r.PartDescId, Quality: r.Quality}
		if r.GameItemId != nil {
			st.GameItemId = *r.GameItemId
		}
		if r.BaseGameItemId != nil {
			st.BaseGameItemId = *r.BaseGameItemId
		}
		if r.ProgressiveWeaponDetails != nil && r.ProgressiveWeaponDetails.ItemProgressSpec != nil {
			st.Progress = r.ProgressiveWeaponDetails.ItemProgressSpec
		}
		h.istatic[r.ItemDescId] = st
		if r.ContenderDetails != nil && r.ContenderDetails.ContenderProgressSpec != nil {
			sp := r.ContenderDetails.ContenderProgressSpec
			if sp.PreviewSkinSetId != "" {
				seen := false
				for _, c := range h.contenderSkins {
					if c.SetId == sp.PreviewSkinSetId {
						seen = true
						break
					}
				}
				if !seen {
					h.contenderSkins = append(h.contenderSkins, contenderSkin{SetId: sp.PreviewSkinSetId, HairId: sp.PreviewHairDescId})
				}
			}
		}
	}
	h.logf("info", "物品静态表已载入：%d 条（大厅外观用，竞争者外观集合 %d）", len(h.istatic), len(h.contenderSkins))
}

// ---------- 票据 ----------

// defaultTicket 构造一份官方 normal solo 的默认票据（前端 ticket 就这 7 个字段，
// 见 main.js 250637 / 93525 的 issue()）。
func defaultTicket() map[string]any {
	return map[string]any{
		"SeasonId": map[string]any{
			"SeasonId":        seasonID,
			"LeagueType":      "official",
			"PartyType":       "solo",
			"Id":              1,
			"IdType":          1,
			"GameType":        1,
			"SeasonType":      1,
			"PlatformType":    1,
			"IsCurrentSeason": true,
		},
		"AllowAnyMember":     false,
		"AvailableModes":     allMaps,
		"AllowCrossplay":     false,
		"MatchingRegion":     "",
		"IsDuel":             false,
		"IsLanguagePriority": false,
	}
}

// currentTicket 返回当前匹配票据；没有则回 nil。
func (h *host) currentTicket() json.RawMessage {
	h.mmu.Lock()
	defer h.mmu.Unlock()
	if len(h.mm.ticket) > 0 && !isJSONNull(h.mm.ticket) {
		return append(json.RawMessage(nil), h.mm.ticket...)
	}
	return nil
}

// ---------- 外观 ----------

// equipItemDatas 把存档 Equips（当前预设）转成 partyDataView 的 EquipItemDatas。
func (h *host) equipItemDatas(sv *player.Save) []map[string]any {
	key := strconv.Itoa(sv.PresetSlotIdx)
	entries, ok := sv.Equips[key]
	if (!ok || len(entries) == 0) && key != "0" {
		entries = sv.Equips["0"]
	}
	out := make([]map[string]any, 0, len(entries))
	for _, eq := range entries {
		st := h.itemStaticOf(eq.ItemDescId)
		part := eq.PartDescId
		if part == "" {
			part = st.PartDescId
		}
		if isSkinEquip(eq) {
			out = append(out, map[string]any{
				"PartDescId":                   part,
				"ItemDescId":                   nil,
				"GameItemId":                   nil,
				"BaseGameItemId":               nil,
				"GameEffectItemId":             nil,
				"OriginalItemId":               nil,
				"PresetId":                     eq.PresetId,
				"BodyPresetId":                 eq.BodyPresetId,
				"SkinDescId":                   eq.SkinDescId,
				"LobbyPoseWeaponSkinTypes":     nil,
				"ContenderCustomizationOption": nil,
			})
			continue
		}
		out = append(out, map[string]any{
			"PartDescId":                   part,
			"ItemDescId":                   eq.ItemDescId,
			"GameItemId":                   st.GameItemId,
			"BaseGameItemId":               st.BaseGameItemId,
			"GameEffectItemId":             nil,
			"OriginalItemId":               nil,
			"PresetId":                     nil,
			"BodyPresetId":                 nil,
			"SkinDescId":                   nil,
			"LobbyPoseWeaponSkinTypes":     nil,
			"ContenderCustomizationOption": nil,
		})
	}
	return out
}

// playerCardMap 是 partyDataView 里 UserState.PlayerCard（以及 GetPlayerCardForAccount）的形状。
func (h *host) playerCardMap() map[string]any {
	return h.playerCardMapFor(h.accountID, h.nickname)
}

// playerCardMapFor 按账号生成 PlayerCard。GetPlayerOverview 的 PlayerCardData 读
// NetId（chunk 4695：o.substring(o.indexOf(".")+1) 做 Xbox 卡片）与 IsPlusAccount。
func (h *host) playerCardMapFor(aid int64, nick string) map[string]any {
	return map[string]any{
		"AccountId":        aid,
		"Nickname":         nick,
		"NetId":            fmt.Sprintf("repubg-local-net-%d", aid),
		"IsPlusAccount":    false,
		"Origin":           "steam",
		"OriginType":       2,
		"PartnerId":        "",
		"ClanData":         map[string]any{"ClanId": "", "ClanName": "", "ClanLevel": 0, "ClanTag": "", "ClanplateId": ""},
		"Equips":           []any{},
		"FavoriteMedals":   []any{},
		"SurvivalStatData": map[string]any{"Level": 1, "Tier": 0},
		"ReputationLevel":  0,
	}
}

// profileViewPayload 构造 GetPlayerOverview / GetPlayerOverviewForAccountInMatch 的 Result。
//
// 前端消费：
//   - chunk 4695 fetchOverviewTabView：profileView.PlayerCardData.NetId / Origin，profileView.Equips
//     → convertToProfileCharacterLiveViewData → (0,re.h)(t.Equips)（模块 48147，必须含
//     PartDescId = partdesc.face/hair/makeup 且带 SkinDescId/PresetId/BodyPresetId，否则返回
//     null 不创建角色；对 Equips 直接 .find，所以必须是数组）
//   - chunk 6993 概要页：LastMatchId（!! 判断是否展示战绩）、StatsForLastMatch / RankPoint /
//     TopRankCareer（均带 ?. 兜底）
func (h *host) profileViewPayload(sv *player.Save, aid int64, nick string) map[string]any {
	equips := []map[string]any{}
	if aid == h.accountID && sv != nil {
		equips = h.equipItemDatas(sv)
	}
	return map[string]any{
		"PlayerCardData":    h.playerCardMapFor(aid, nick),
		"Equips":            equips,
		"LastMatchId":       "",
		"StatsForLastMatch": nil,
		"RankPoint":         nil,
		"TopRankCareer":     nil,
	}
}

// broUserStateJSON 构造 GetBroUserStatesByAccountId 的数组元素。
// chunk 4695 convertToProfilePlayer 读：AccountId / ClanData / Nickname / Origin / OriginType /
// PlayerStatus（→ new PlayerStatus(...)）/ ReputationLevel。
func (h *host) broUserStateJSON(sv *player.Save, aid int64, nick string) map[string]any {
	now := time.Now().UTC().Format(time.RFC3339)
	equips := []map[string]any{}
	if aid == h.accountID && sv != nil {
		equips = h.equipItemDatas(sv)
	}
	return map[string]any{
		"AccountId":       aid,
		"Nickname":        nick,
		"Origin":          "steam",
		"OriginType":      2,
		"PlayerNetId":     fmt.Sprintf("repubg-local-net-%d", aid),
		"LastOnlineTime":  now,
		"ReputationLevel": 0,
		"PlayerStatus": map[string]any{
			"OnlineStatus":   1, // OutGame
			"GroupStatus":    0, // SoloParty
			"MatchingStatus": 0, // NotMatching
			"PresenceStatus": 0, // Lobby
		},
		"ClanData":       map[string]any{"ClanId": "", "ClanName": "", "ClanTag": "", "ClanLevel": 0, "ClanplateId": ""},
		"RankedModeData": map[string]any{"DisplayNameTagDisabled": false, "RankPointTitle": "", "PreviousSeasonRankPointTitle": ""},
		"PlayerCard":     h.playerCardMapFor(aid, nick),
		"Equips":         equips,
	}
}

// ---------- partyDataView ----------

func (h *host) partyUserJSON(sv *player.Save) map[string]any {
	now := time.Now().UTC().Format(time.RFC3339)
	return map[string]any{
		"MemberIndex":    0,
		"LeagueBans":     []any{}, // main.js 2103939 getActiveBanEndTimes: t.LeagueBans.filter(...)，缺了直接抛
		"EquipItemDatas": h.equipItemDatas(sv),
		"UserState": map[string]any{
			"AccountId":      h.accountID,
			"Nickname":       h.nickname,
			"Origin":         "steam",
			"OriginType":     2,
			"PlayerNetId":    fmt.Sprintf("repubg-local-net-%d", h.accountID),
			"LastOnlineTime": now,
			"PlayerStatus": map[string]any{
				"OnlineStatus":   1, // OutGame
				"GroupStatus":    0, // SoloParty
				"MatchingStatus": 0, // NotMatching
				"PresenceStatus": 0, // Lobby
			},
			"ClanData":       map[string]any{"ClanId": "", "ClanName": "", "ClanTag": "", "ClanLevel": 0, "ClanplateId": ""},
			"RankedModeData": map[string]any{"DisplayNameTagDisabled": false, "RankPointTitle": "", "PreviousSeasonRankPointTitle": ""},
			"PlayerCard":     h.playerCardMap(),
		},
	}
}

// partyDataView 构造 PartyDataViewChanged 的第一个参数。
func (h *host) partyDataView() map[string]any {
	var sv *player.Save
	if s, err := h.saveForRead(); err == nil && s != nil {
		sv = s
	} else {
		sv = &player.Save{}
	}
	var ticket any = defaultTicket()
	if raw := h.currentTicket(); len(raw) > 0 {
		ticket = raw
	}
	return map[string]any{
		"PartyId":                   fmt.Sprintf("repubg-party-%d", h.accountID),
		"PartyLeaderId":             h.accountID,
		"Ticket":                    ticket,
		"PartyUsers":                []any{h.partyUserJSON(sv)},
		"CompetitiveInvalidReasons": []any{},
	}
}

// markPartyPush 表示 partyDataView 变了（票据 / 外观变化后调用）。
func (h *host) markPartyPush() {
	h.partyDirty.Store(true)
}

// flushPartyPush 在 WS 回包之后把待推送的 PartyDataViewChanged 发出去。
func (h *host) flushPartyPush() {
	if !h.partyDirty.Swap(false) {
		return
	}
	if !h.hasConn() {
		h.partyDirty.Store(true)
		return
	}
	h.push("PartyDataViewChanged", "", h.partyDataView(), false)
}
