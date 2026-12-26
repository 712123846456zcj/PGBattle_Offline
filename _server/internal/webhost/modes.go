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
// ModeId    : main.js 4620631 常量表里的完整包路径
const (
	mapErangel = "/Game/Maps/Erangel/Erangel_Main"
	mapMiramar = "/Game/Maps/Desert/Desert_Main"
	mapSanhok  = "/Game/Maps/Savage/Savage_Main"
	mapVikendi = "/Game/Maps/DihorOtok/DihorOtok_Main"
	mapRange   = "/Game/Maps/Range/Range_Main"
	mapItaly   = "/Game/Maps/Arcade/Italy/Italy_Main"
	mapHaven   = "/Game/Maps/Heaven/Heaven_Main"
	mapKarakin = "/Game/Maps/Summerland/Summerland_Main"
	mapTaego   = "/Game/Maps/Tiger/Tiger_Main"
	mapDeston  = "/Game/Maps/Kiki/Kiki_Main"
	mapParamo  = "/Game/Maps/Chimera/Chimera_Main"
)

const seasonID = "season.202611"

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
	{"airoyale", "squad", []string{mapErangel}, "featuredselectable"},
	{"airoyale", "squad-fpp", []string{mapErangel}, "featuredselectable"},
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
			b.WriteString(`"MatchEntryLimitSummary":{"MatchEntryLimitType":"none","RemainCount":0,"RemainPlayTimeSeconds":0},`)
			b.WriteString(`"ModeDataSummaries":[`)
			for k, m := range e.maps {
				if k > 0 {
					b.WriteString(",")
				}
				featured := e.setting == "featuredselectable" && k == 0
				fmt.Fprintf(&b,
					`{"ModeId":%q,"ModeSettings":%q,"ModeSetting":%q,"IsOpened":true,"Region":"","PartyType":%q,"Featured":%t,"SubmodeIds":[],"ModeMapSizeInfo":{}}`,
					m, e.setting, e.setting, e.party, featured)
			}
			b.WriteString(`]}`)
		}
	}
	b.WriteString(`}}`)
	return b.String()
}
