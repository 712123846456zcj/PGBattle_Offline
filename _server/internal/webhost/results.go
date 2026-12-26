package webhost

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// resultFor 返回某个 UserProxyApi 方法的 result 载荷。
//
// 设计原则：
//  1. **绝不返回 null** —— 前端大量 `x.Foo.Bar` 直接取值，null 会抛
//     「null is not an object」，整个 setInitialState 链路就此中断。
//  2. 未知方法统一给 `{}`，让前端走到「有页面但空数据」，比崩掉强得多。
//  3. 已知方法按 main.js 里真实读取的字段给最小骨架，字段名逐个从代码里抄。
//
// resultFor 是 RPC 应答的统一入口。
//
// **重要**：带命名空间的方法（形如 `merchandiser@MerchandiserUserApi@GetSupplyBayTabDynamics`）
// 前端读的是 `({Result, Error})` 信封 —— 见 main.js 3194677 / 3192894 / 3363816：
//
//	.pipe(map(({Result:tt, Error:pt}) => { if (pt) throw pt; return cb({supplyBayTabDynamics: tt}) }))
//
// 直接返回裸数据会让 `tt` 变 undefined，下游 `.filter/.map` 全炸，于是无限重试。
func (h *host) resultFor(method string, args []json.RawMessage, corr string) json.RawMessage {
	// 动态数据层优先：背包 / 开箱 / 装备 / 匹配 这些会改存档的方法走 game.go
	if out := h.dynamicResult(method, args, corr); out != nil {
		return out
	}
	inner := h.resultInner(method, args)
	if needsEnvelope(method) {
		return json.RawMessage(`{"Result":` + string(inner) + `,"Error":null}`)
	}
	return inner
}

// needsEnvelope 判断这个方法前端是否按 `{Result, Error}` 信封解包。
// 名单在 envelope_gen.go（envelopeList，由 tools/scripts/envelope_scan.py 扫描 main.js 得到）。
func needsEnvelope(method string) bool {
	m := strings.ToLower(method)
	if i := strings.LastIndex(m, "@"); i >= 0 {
		m = m[i+1:]
	}
	return envelopeMethods[m]
}

func (h *host) resultInner(method string, args []json.RawMessage) json.RawMessage {
	m := strings.ToLower(method)
	// 去掉 `inventory@InventoryUserApi@` 这类命名空间前缀
	if i := strings.LastIndex(m, "@"); i >= 0 {
		m = m[i+1:]
	}
	switch m {
	case "getopengameinfo":
		// main.js 1:4010473 / 1:4010518 直接取 MatchingRegion 与 MatchmakingMetadataSummaries；
		// 1906043 处用 Object.keys(...).length 判空，非空才不弹 Game Version Mismatch。
		// 248802 处按 {SeasonId:{LeagueType,PartyType}, ModeDataSummaries:[{ModeId}]} 消费。
		// ModeId = UE 包路径（main.js 4620631 常量表），PartyType = solo/duo/squad[+-fpp]。
		return raw(openGameInfo)
	case "getusermatchinginfo":
		return raw(`{"UserMatchState": 0, "MatchingDelayMs": 0}`)
	case "setpresence":
		// 动作类调用也要给非 null，前端会取 .Error
		return raw(`{}`)
	case "getuiflags":
		return raw(`{}`)
	case "checknewseasonpopup":
		return raw(`{"IsPopupNeeded": false, "SeasonId": ""}`)
	case "getcurrentseasonsummaryview":
		return raw(`{
			"SeasonId": "season.202611",
			"SeasonName": "PGC 2026",
			"CurrentLevel": 1,
			"CurrentXp": 0,
			"NextLevelXp": 1000,
			"RemainingDays": 17,
			"PassId": "eventpassdesc.202611",
			"TemporaryBan": {"IsBanned": false, "BanType": 0, "BanEndDate": null, "Reason": ""},
			"CurrentRankPoint": 0,
			"PeakRankPoint": 0,
			"CurrentTier": 0,
			"IsRanked": true,
			"PartyType": "squad"
		}`)
	case "getinventory":
		return raw(`{"Items": [], "EquippedItems": [], "ItemProgress": []}`)
	case "getallitemprogressuserstates":
		return raw(`[]`)
	case "getallcontenderprogressuserstates":
		return raw(`[]`)
	case "getaccountmemos":
		// main.js 3088574：getAccountMemos() 解构 {Error,Result} 后 dispatch accountMemoList:E，
		// reducer 对 E 做 upsertMany —— E 必须是数组，给对象会抛 ye-of-re。
		return raw(`[]`)
	case "getusernotificationlistbyuser":
		// main.js 3137433：He.reverse() 直接调在返回值上 —— 必须裸数组。
		return raw(`[]`)
	case "loadsurveystousernotification":
		// 前端这个调用是「把问卷塞进通知列表」，属于动作类；给 null 会让前端走进
		// 无限重试（实测每 0.6 秒一次）并在 .Error 上抛 null is not an object。
		return raw(`{"Surveys": [], "SurveyList": [], "UpdatedNotifications": []}`)
	case "getbrouserstatesbyorigin":
		return raw(`[]`)
	case "getbanners":
		// main.js 3105108：filterBanner(t) 里 t?.length / t.filter —— 裸数组，空数组直接放过。
		return raw(`[]`)
	// 前端真实调用名是 GetAvaiIableEventsAndProgress —— 注意 Avai**I**able 里是大写字母 I，
	// ToLower 之后会变成 getavaiiableeventsandprogress（双 i）。按小写拼写永远匹配不到。
	case "getavaiiableeventsandprogress", "getavaiableeventsandprogress":
		return raw(`[]`)
	case "getcareersummaryview":
		// 前端在 main.js 1:4161855 处对每条武器统计取 LevelThresholds / Level / Xp / TierCurrent，
		// 给空数组就不会走到那段映射，也就不会抛 'ye of re'。
		return raw(`{
			"WeaponStats": [],
			"MapStats": [],
			"ModeStats": [],
			"CareerStats": [],
			"SeasonStats": [],
			"MatchHistorySummary": [],
			"TotalStats": {},
			"WeaponConfigSummaries": {},
			"WeaponSummaries": [],
			"LevelThresholds": [0],
			"TierUpWeaponIds": [],
			"RecentMatches": []
		}`)
	case "getplayerfriendsviewonlogin":
		// 前端 social reducer 对 4 个数组都做 entityAdapter.upsertMany：
		// Friends / BlockedFriendRequests / IncomingPendingRequests / OutgoingPendingFriendRequests。
		// 缺字段 -> upsertMany(undefined) 抛 `TypeError: undefined is not an object (evaluating 'ye of re')`。
		return raw(`{"Friends": [], "BlockedFriendRequests": [], "IncomingPendingRequests": [], "OutgoingPendingFriendRequests": [], "RecentPlayers": [], "IsIncomingFriendRequestsEnabled": true, "IsJoinTeamDisabled": false, "IsReceiveFriendsLoginNotificationDisabled": false}`)
	case "getclanviewonlogin":
		// main.js 3753500 clan reducer：
		//   clanHistories: y.ClanHistories.map(...)  —— 无兜底，缺了直接抛 y.ClanHistories.map
		//   e.setMany(y.ClanContributions) / y.ClanLastWeekContributions  —— 同样要求数组
		//   ClanInfo 四个时间字段会被 new Date(...) 包一层
		// reducer 对 myClan.ClanMembers 直接 upsertMany（无兜底），需要数组；ClanInvitations/ClanJoinRequests 有兜底但一并给全。
		return raw(`{
			"Clan": {},
			"ClanInfo": {
				"ClanId": "", "ClanName": "", "ClanTag": "", "ClanLevel": 0, "ClanMasterAccountId": 0,
				"MasterLastOnlineTime": "2026-12-26T00:00:00Z",
				"LastNameChangeTime": "2026-12-26T00:00:00Z",
				"LastTagChangeTime": "2026-12-26T00:00:00Z",
				"SandboxModeEndTime": "2026-12-26T00:00:00Z",
				"NextWeeklyResetTime": "2027-01-04T00:00:00Z"
			},
			"ClanHistories": [],
			"ClanChallenge": {},
			"ClanContributions": [],
			"ClanLastWeekContributions": [],
			"Members": [],
			"ClanMembers": [],
			"ClanInvitations": [],
			"ClanJoinRequests": []
		}`)

	case "getuserclanmissionviewonlogin":
		// main.js 4589843 clan 选择器：clanConfigView && clanUserMission ? clanUserMission.MissionList.map(...)
		// —— MissionList 无兜底，默认 {} 会抛 `We.MissionList.map`。另外 3269769 读 NextWeeklyResetTime。
		return raw(`{
			"MissionList": [],
			"MissionConfig": {},
			"ClanMissions": [],
			"NextWeeklyResetTime": "2027-01-04T00:00:00Z",
			"RemainingFreeDailyMissionResetCount": 0
		}`)
	case "getsuggestedteammatelist":
		// main.js 3164664：getSuggestedTeammateList2() -> wf({suggestionPool:F})，
		// 随后 makeSuggestions 里 c.filter(...)（c 即 suggestionPool）。必须是数组。
		return raw(`[]`)
	case "getskindesc":
		// main.js 3147974：skinDescList -> reducer skin.descs，随后 selectors 里 descs.length>0 才放行，
		// 给对象会让 .length 为 undefined，角色初始化卡住。
		return raw(`[]`)
	case "getplayercardforaccount", "getplayercardforaccountbyid":
		// main.js 4770732 / 3809300：PlayerCard 必须有 ClanData（直接 w.ClanData.ClanTag）、
		// Equips（.find）、FavoriteMedals、SurvivalStatData（.Level/.Tier）。
		// 也要有 Origin 字段，否则会走 v1 转换分支。
		aid := h.accountID
		if len(args) > 0 {
			if v, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(string(args[0])), `"`), 10, 64); err == nil {
				aid = v
			}
		}
		return json.RawMessage(fmt.Sprintf(`{"AccountId":%d,"Nickname":%q,"Origin":"steam","OriginType":2,"PartnerId":"","ClanData":{"ClanId":"","ClanName":"","ClanLevel":0,"ClanTag":"","ClanplateId":""},"Equips":[],"FavoriteMedals":[],"SurvivalStatData":{"Level":1,"Tier":0},"ReputationLevel":0}`, aid, h.nickname))
	case "getplayercardsformultipleaccounts":
		return raw(`[]`)
	case "getesportsstreaminginfo":
		// main.js 3495422：esports 选择器直接 R.flatMap(S=>S.StreamingInfo.StreamingScheduleInfo)
		// （store 初值 EsportsStreamingInfo: []）。给 {} 会抛 flatMap is not a function，
		// 打断 /game/publicmatch 的模板渲染 —— 这就是大厅主区全黑的那个错。
		return raw(`[]`)
	case "getcareermedalsummaryview":
		return raw(`{"Medals": [], "MedalCompletionPercentages": [], "MedalProgress": [], "FavoriteCareerMedalDescIds": []}`)
	case "getloggedinweaponmasteryinfo":
		return raw(`{"Weapons": [], "WeaponSummaries": [], "WeaponConfigSummaries": {}, "LevelThresholds": [0], "TierUpWeaponIds": []}`)
	case "getcurrentweaponmasteryconfiguration":
		return raw(`{"WeaponConfigSummaries": {}, "LevelThresholds": [0], "MaxLevel": 100, "TierBaseLevels": []}`)
	case "getsurvivalmasteryinfo":
		return raw(`{"Level": 1, "Xp": 0, "LevelThresholds": [0], "Tier": 0, "MaxLevel": 500, "SurvivalMasteryInfo": {}}`)
	case "getsurvivalmasteryconfig":
		return raw(`{"LevelThresholds": [0], "LevelThresholdsByTier": [], "RewardConfig": null, "MaxLevel": 500}`)
	case "getavailableworkshopoverviewdisplays":
		return raw(`[]`)
	case "getavailablespecialcraftmetadatadisplays":
		// 前端对返回值直接 .filter / .map（main.js 21942 处），必须是数组
		return raw(`[]`)
	case "getblocks":
		return raw(`[]`)
	case "getcurrentstepups":
		return raw(`[]`)
	case "getcurrenttokenshop":
		return raw(`[]`)
	case "getsalesitemdynamicdatas":
		return raw(`[]`)
	case "getsupplybaytabdynamics":
		return raw(`[]`)
	case "getreputationplayerrecordview":
		// main.js 3036069：reputationPlayerRecord 读 CurrentLevel / LevelRead / PreviousLevel。
		return raw(`{"ReputationLevel": 0, "ReputationPoint": 0, "CurrentLevel": 0, "LevelRead": 0, "PreviousLevel": 0}`)
	}
	return raw(`{}`)
}

func raw(s string) json.RawMessage {
	var buf strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch r {
		case '\n', '\t', '\r':
			continue
		}
		buf.WriteRune(r)
	}
	return json.RawMessage(buf.String())
}
