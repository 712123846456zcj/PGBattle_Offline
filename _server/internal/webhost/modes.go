package webhost

import (
	"fmt"
	"strings"
	"time"
)

// 模式元数据（MatchmakingMetadataSummaries）自造。
//
// 为什么必须自造：这份数据由原生层隧道下发，官方抓包拿不到；前端却在
// main.js 1906043 处用 `Object.keys(...).length > 0` 判空，为空就强制跳转
// 并弹「Game Version Mismatch.」，大厅中间永远空白。
//
// 结构（来自 main.js 的消费代码，实测确认）：
//
//	MatchmakingMetadataSummaries = map<唯一键, summary>
//
// 关键点：**值是单个 summary 对象，不是数组**。前端 main.js 4170280 `Q0` 类
// `findOpenMatchList(league)` = `Object.values(this.metadata).filter(S=>S.SeasonId.LeagueType===league)
// .filter(S=>S.IsOpened)`，main.js 3061073 也是 `Object.entries(...).filter(([,v])=>v.SeasonId?.LeagueType===...)`
// —— 值若为数组，`S.SeasonId` 为 undefined 直接抛 TypeError。
// 键名只是取回用的索引（`Ut[key]`），用 "<league>:<party>" 即可。
//
// summary 结构：
//
//	{ SeasonId: { SeasonId, LeagueType, PartyType, Id, IdType, GameType, SeasonType,
//	              PlatformType, IsCurrentSeason },
//	  IsOpened, IsFpp, ModeSelectType, IsDuelAvailable,
//	  Schedule: { ScheduleType: "allTime", DailySchedules: [], TimeSchedules: [ { OpenTime, CloseTime } ] },
//	  MatchEntryLimitSummary: { MatchEntryLimitType, RemainCount, RemainPlayTimeSeconds },
//	  ModeDataSummaries: [ { ModeId, ModeSettings, ModeSetting, IsOpened, Region, PartyType,
//	                         Featured, SubmodeIds, ModeMapSizeInfo } ] }
//
// 注意 TimeSchedules 用的是 OpenTime/CloseTime（main.js 1919262 `YI(n)` 读这两个字段），
// 不是 StartTime/EndTime；competitive 的 ModeDataSummaries[0] 必须有 SubmodeIds 数组
// （main.js 4011788）；airoyale 的 MatchEntryLimitSummary 必须存在（main.js 4012129）。
//
// LeagueType: official / competitive / seasonal / airoyale / arcade / trainingroom /
//
//	tutorialatoz / rumble / ugchub / custom
//
// PartyType : solo / duo / squad / solo-fpp / duo-fpp / squad-fpp / clansolo
// ModeId    : **短 key**（erangel/miramar/sanhok/vikendi/taego_official/deston…），
// 不是完整包路径！FE main.js 3908306 `playMapTr(N)` 用 `p.Cu[N] || "XB:"+N.toUpperCase()`
// 查本地化 key（Cu 表在模块 36646，键：quick/erangel_old/erangel/sanhok/miramar/
// vikendi/karakin/paramo/haven/taego/taego_official/deston/rondo/random/training…），
// 地图缩略图 `images/play/match-setting-page/map-thum/<N>.jpg` 也直接用 N。
// 之前填完整路径导致选图页显示 `XB:/GAME/MAPS/DESERT/DESERT_MAIN` + `?X? 地图`。
const (
	mapErangel = "erangel"
	mapMiramar = "miramar"
	mapSanhok  = "sanhok"
	mapVikendi = "vikendi"
	mapRange   = "training"
	mapItaly   = "italy"
	mapHaven   = "haven"
	mapKarakin = "karakin"
	mapTaego   = "taego_official"
	mapDeston  = "deston"
	mapParamo  = "paramo"
	// mapErangelAI 是「休闲模式」（12 人 + 88 AI）。FE 模块 36646 的 Cu 表里
	// erangel_airoyale → "AIROYALE02:SELECTPAGE_TITLE_01"（= 休闲模式），
	// 且 main.js 1959587 `isAIRoyaleModeMap` 用 aiRoyale summaries 的 ModeId 匹配。
	// 之前填 "erangel" 会和官方普通模式的艾伦格重名，被去重后休闲模式卡片整张消失。
	mapErangelAI = "erangel_airoyale"
)

const seasonID = "season.202611"

// mapSize 是选图页卡片副标题/详情页副标题的「地图尺寸」文本。
// FE main.js 1925883 的 matchSettingPagePresenter 把 ModeDataSummaries[].ModeMapSizeInfo
// 直接存进 mapSizeInfo[ModeId]，getMapSize(t) 原样返回该值并渲染：
//   - 卡片里 `getMapSize(t)` → 传空对象 `{}` 时显示成 `[object Object]`
//   - 详情页 `getSelectedMapSize() + " " + tr("XB:MAP")` → `{}` 被管道转成 `?X? 地图`
//
// 官方这里就是字符串（1x1/2x2/3x3/4x4/6x6/8x8），不是对象。
var mapSize = map[string]string{
	mapErangel:   "8x8",
	mapMiramar:   "8x8",
	mapSanhok:    "4x4",
	mapVikendi:   "8x8",
	mapTaego:     "8x8",
	mapDeston:    "8x8",
	mapKarakin:   "3x3",
	mapParamo:    "3x3",
	mapHaven:     "1x1",
	mapItaly:     "1x1",
	mapRange:     "",
	mapErangelAI: "8x8",
}

type modeEntry struct {
	league  string
	party   string
	maps    []string
	setting string // selectable / featuredselectable / random
}

var allMaps = []string{mapErangel, mapMiramar, mapSanhok, mapVikendi, mapTaego, mapDeston}

var defaultModes = []modeEntry{
	{"official", "solo", allMaps, "selectable"},
	{"official", "solo-fpp", allMaps, "selectable"},
	{"official", "duo", allMaps, "selectable"},
	{"official", "duo-fpp", allMaps, "selectable"},
	{"official", "squad", allMaps, "selectable"},
	{"official", "squad-fpp", allMaps, "selectable"},
	{"competitive", "squad", []string{mapErangel}, "selectable"},
	{"competitive", "squad-fpp", []string{mapErangel}, "selectable"},
	{"seasonal", "squad", []string{mapErangel, mapMiramar}, "selectable"},
	{"seasonal", "squad-fpp", []string{mapErangel, mapMiramar}, "selectable"},
	{"airoyale", "squad", []string{mapErangelAI}, "featuredselectable"},
	{"airoyale", "squad-fpp", []string{mapErangelAI}, "featuredselectable"},
	{"arcade", "solo", []string{mapItaly}, "selectable"},
	{"trainingroom", "solo", []string{mapRange}, "selectable"},
}

// leagueOrder 决定 JSON 里出现的键，即使某类没数据也给出空数组，
// 免得前端拿到 undefined 再去 .length。
var leagueOrder = []string{
	"official", "competitive", "seasonal", "airoyale",
	"arcade", "trainingroom", "tutorialatoz", "rumble", "ugchub", "custom",
}

// openGameInfo 是 GetOpenGameInfo 的 result 载荷。
var openGameInfo = buildOpenGameInfo()

func buildOpenGameInfo() string {
	byLeague := map[string][]modeEntry{}
	for _, e := range defaultModes {
		byLeague[e.league] = append(byLeague[e.league], e)
	}
	// 开放窗口按启动时刻动态生成（原先写死到 2026-12-16，过期后模式卡会被判成已关闭）
	now := time.Now().UTC()
	openTime := now.Add(-24 * time.Hour).Format("2006-01-02T15:04:05Z")
	closeTime := now.Add(180 * 24 * time.Hour).Format("2006-01-02T15:04:05Z")

	var b strings.Builder
	b.WriteString(`{"MatchingRegion":"","OpenGameInfoVersion":1,"CustomGameSelectableRegions":[],"MatchmakingMetadataSummaries":{`)
	first := true
	for _, league := range leagueOrder {
		for _, e := range byLeague[league] {
			if !first {
				b.WriteString(",")
			}
			first = false
			isFpp := strings.HasSuffix(e.party, "-fpp")
			fmt.Fprintf(&b, "%q:{", league+":"+e.party)
			fmt.Fprintf(&b,
				`"SeasonId":{"SeasonId":%q,"LeagueType":%q,"PartyType":%q,"Id":1,"IdType":1,"GameType":1,"SeasonType":1,"PlatformType":1,"IsCurrentSeason":true},`,
				seasonID, e.league, e.party)
			fmt.Fprintf(&b, `"IsOpened":true,"IsFpp":%t,"ModeSelectType":%q,"IsDuelAvailable":false,`, isFpp, e.setting)
			fmt.Fprintf(&b, `"Schedule":{"ScheduleType":"allTime","DailySchedules":[],"TimeSchedules":[{"OpenTime":%q,"CloseTime":%q}]},`, openTime, closeTime)
			// 休闲模式（airoyale）有每日次数限制：FE main.js 4010054 的 ye 选择器读
			// MatchEntryLimitSummary.RemainCount，0 会被 isLimitedMap / $isAiRoyaleDisabled
			// 判成「今日次数已用完」→ 卡片上锁、开始按钮置灰。
			remain := 0
			if e.league == "airoyale" {
				// 单位是**秒**：FE main.js 4010054 ye 选择器取 RemainCount（type 非
				// specificUtcTimeResetByPlayTime 时）→ 4012633 `$aiRoyaleRemaining` →
				// ordo-time-indicator-static-seconds(validSeconds)，按 天/时/分/秒 拆开显示。
				// 官方每日 1 小时，本地改成 24 小时 = 86400 秒。
				remain = 24 * 3600
			}
			fmt.Fprintf(&b, `"MatchEntryLimitSummary":{"MatchEntryLimitType":"none","RemainCount":%d,"RemainPlayTimeSeconds":0},`, remain)
			b.WriteString(`"ModeDataSummaries":[`)
			for k, m := range e.maps {
				if k > 0 {
					b.WriteString(",")
				}
				featured := e.setting == "featuredselectable" && k == 0
				fmt.Fprintf(&b,
					`{"ModeId":%q,"ModeSettings":%q,"ModeSetting":%q,"IsOpened":true,"Region":"","PartyType":%q,"Featured":%t,"SubmodeIds":[],"ModeMapSizeInfo":%q}`,
					m, e.setting, e.setting, e.party, featured, mapSize[m])
			}
			b.WriteString(`]}`)
		}
	}
	b.WriteString(`}}`)
	return b.String()
}
