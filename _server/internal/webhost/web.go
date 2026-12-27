// Package webhost 提供「本地 Bro 大厅站」：静态前端 + PublicProxyApi 桩。
//
// 目的：让客户端把大厅地址指向本机时，前端能加载、接口能应答，
// 从而验证「客户端接入本地」这一步。真实的账号态仍走原生层隧道，不在本包范围内。
//
// 目录约定（由 tools/capture/export_static.py 生成）：
//
//	<root>/front/     prod-live-front.*  的资源，保留原始路径
//	<root>/images/    prod-live-images.* 的资源（图标）
//	<root>/api/       <Method>.json      已解信封的响应体；<Method>.gz.b64 压缩型原始 payload
package webhost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"repubg.local/server/internal/crate"
	"repubg.local/server/internal/gamedata"
	"repubg.local/server/internal/logx"
	"repubg.local/server/internal/player"
)

const apiPrefix = "/publicproxy/PublicProxyApi/"

// apiMarker 同时兼容两种网关前缀：
//   - /publicproxy/PublicProxyApi/<M>  线上 cfentry 的 PublicProxyApi
//   - /userproxy/PublicProxyApi/<M>    前端 broConfiguration 里的 userproxy 入口
const apiMarker = "/PublicProxyApi/"

// MatchOptions 是匹配 / 人机 / 脱机对局的运行参数（来自 server.json 的 bots / match 节）。
type MatchOptions struct {
	DelayMs          int      // 点开始匹配后多久进入 Gaming（毫秒）
	LaunchOffline    bool     // 进入 Gaming 后下发 offline 桥命令（进 POBG 离线对局）
	PushStartGame    bool     // 同时推送 StartGameConfirmed（需要真实游戏服）
	GameServerAddr   string   // PushStartGame 时下发的游戏服地址
	ModeName         string   // 默认模式名（票据解析不出时用）
	BotsEnabled      bool     // 是否生成补位人机
	BotsCount        int      // 未设置总人口时的兼容补位数量
	Population       int      // 普通/标准模式总人口（含本地玩家）
	CasualPopulation int      // 休闲模式总人口（含本地玩家）
	BotsTeamSize     int      // 人机队伍人数
	BotDifficulty    string   // easy | normal | hard
	FillTeam         bool     // 本地玩家队伍空位也用人机填满
	BotNames         []string // 人机名字池
}

// Options 是站点初始化参数。
type Options struct {
	Root          string // 站点根目录
	Version       string // 写进 /__repubg/info
	Log           *logx.Logger
	Players       *player.Store   // 玩家存档（背包 / 货币 / 匹配记录）
	Gamedata      *gamedata.Index // ID 索引（物品部位 partdesc、品质）
	Crates        *crate.Table    // 卡池概率表（空则从 <Root>/api 现加载）
	CasualRuntime CasualRuntime   // nil until an authorized native runtime is available
	Match         MatchOptions    // 匹配 / 人机 / 脱机对局
}

type host struct {
	root    string
	version string
	log     *logx.Logger
	seq     atomic.Uint64
	hits    atomic.Uint64
	misses  atomic.Uint64
	stubs   atomic.Uint64

	// 本地账号占位：ConnectionAccepted 里要带 accountId 与昵称
	accountID int64
	nickname  string

	// 命令通道：服务端 → 页面 → 原生桥
	cmds cmdBox

	// 动态数据层：玩家存档 / ID 索引 / 卡池概率表
	players       *player.Store
	gamedata      *gamedata.Index
	crates        *crate.Table
	mopts         MatchOptions
	casualRuntime CasualRuntime

	// WS 连接表（服务端主动推送用）
	cmu   sync.Mutex
	conns map[*wsConn]bool

	// 匹配状态机
	mmu sync.Mutex
	mm  matchRuntime

	// 卡池掷骰
	rollMu sync.Mutex
	rng    *rand.Rand
	// GM「总抽取模式」：drawMode 见 crate.DrawMode*，drawTarget 只在 specificgold 时用
	drawMode   string
	drawTarget string
	// drawGoldRate：default 模式下的每抽出金率（0..1），见 crate.RollWithGoldRate（默认 0.10）
	drawGoldRate float64
	// gm-crate-mode.json 的 mtime（热重载判断，见 drawmode_persist.go）
	drawModeMtimeMu sync.Mutex
	drawModeMtime   time.Time

	// 物品静态表（大厅外观用，懒加载）
	istaticOnce    sync.Once
	imu            sync.RWMutex
	istatic        map[string]itemStatic
	contenderSkins []contenderSkin

	// 待推送 PartyDataViewChanged（票据 / 外观变化时置位，WS 回包后 flush）
	partyDirty atomic.Bool

	// 待推送 LobbyCustomizeInitialized（3D 大厅场景 Solo/DuoOrSquad 的开关，见 lobbycustomize.go）
	lobbyCustomizeDirty atomic.Bool
}

// newCorr 生成一个形似 UUID 的相关 ID，前端只当日志字段用。
func (h *host) newCorr() string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", h.seq.Add(1))
}

// New 构造站点处理器。root 不存在时不报错，只会在日志里提示并返回 404。
func New(opt Options) http.Handler {
	return newHost(opt)
}

// NewWithBridge 除了 handler 之外，再返回一个命令通道句柄，供 GM 等模块下发桥命令。
func NewWithBridge(opt Options) (http.Handler, Bridge) {
	h := newHost(opt)
	return h, Bridge{h: h}
}

func newHost(opt Options) *host {
	h := &host{
		root:          opt.Root,
		version:       opt.Version,
		log:           opt.Log,
		accountID:     76561199647066448,
		nickname:      "本地玩家",
		players:       opt.Players,
		gamedata:      opt.Gamedata,
		crates:        opt.Crates,
		mopts:         normalizeMatchOpts(opt.Match),
		casualRuntime: opt.CasualRuntime,
		conns:         make(map[*wsConn]bool),
	}
	if st, err := os.Stat(h.root); err != nil || !st.IsDir() {
		h.logf("warn", "站点根目录不存在: %s（静态资源将全部 404）", h.root)
	} else {
		h.logf("info", "站点根目录 %s", h.root)
	}
	if h.players == nil {
		h.logf("warn", "未注入玩家存档（webhost.Options.Players 为空）：背包/货币/匹配记录将不可用")
	}
	if h.crates == nil {
		if t, err := crate.Load(filepath.Join(h.root, "api")); err != nil {
			h.logf("warn", "卡池概率表加载失败: %v（开箱将不可用）", err)
		} else {
			h.crates = t
			h.logf("info", "卡池概率表已加载：%d 个箱子", t.Count())
		}
	}
	h.drawGoldRate = defaultGoldRate
	h.loadDrawMode()
	return h
}

func (h *host) logf(level, format string, args ...any) {
	if h.log == nil {
		return
	}
	switch level {
	case "warn":
		h.log.Warnf(format, args...)
	case "error":
		h.log.Errorf(format, args...)
	default:
		h.log.Infof(format, args...)
	}
}

func (h *host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/__repubg/info":
		h.serveInfo(w, r)
	case r.URL.Path == "/__repubg/jserr":
		h.serveJSErr(w, r)
	case r.URL.Path == "/__repubg/cmd":
		h.serveCmd(w, r)
	case r.URL.Path == "/__repubg/push":
		h.servePush(w, r)
	case strings.Contains(r.URL.Path, apiMarker):
		h.serveAPI(w, r)
	case strings.HasSuffix(r.URL.Path, "/userproxy") && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
		h.serveWS(w, r)
	case strings.HasSuffix(r.URL.Path, "/userproxy"):
		h.serveRPC(w, r)
	default:
		h.serveStatic(w, r)
	}
}

func (h *host) serveInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"service": "repubg-web",
		"version": h.version,
		"root":    h.root,
		"hits":    h.hits.Load(),
		"misses":  h.misses.Load(),
		"stubs":   h.stubs.Load(),
		"local":   h.localCount(),
		"api":     h.apiCount(),
	})
}

func (h *host) apiCount() int {
	ents, err := os.ReadDir(filepath.Join(h.root, "api"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			n++
		}
	}
	return n
}

// localCount 统计本地覆盖桶 web/local 里的文件数（回填的翻译 / 占位图）。
func (h *host) localCount() int {
	n := 0
	_ = filepath.WalkDir(filepath.Join(h.root, "local"), func(_ string, d os.DirEntry, err error) error {
		if err == nil && d != nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// serveAPI 按方法名返回抓到的响应；没有样本时返回一个空壳信封，保证前端不崩。
func (h *host) serveAPI(w http.ResponseWriter, r *http.Request) {
	idx := strings.Index(r.URL.Path, apiMarker)
	name := r.URL.Path[idx+len(apiMarker):]
	name = strings.ReplaceAll(name, "/", "")
	if i := strings.IndexAny(name, "?/"); i >= 0 {
		name = name[:i]
	}
	if !validName(name) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad method name"})
		return
	}
	dir := filepath.Join(h.root, "api")

	// 1) 明文响应体（已解信封的对象）→ 包回 [-1,corr,true,<obj>]
	if raw, err := os.ReadFile(filepath.Join(dir, name+".json")); err == nil {
		h.hits.Add(1)
		h.writeEnvelopeRaw(w, name, string(raw))
		return
	}
	// 2) 压缩型响应体（base64 字符串）→ 包回 [-1,corr,true,"<b64>"]
	if raw, err := os.ReadFile(filepath.Join(dir, name+".gz.b64")); err == nil {
		h.hits.Add(1)
		b64, _ := json.Marshal(strings.TrimSpace(string(raw)))
		h.writeEnvelopeRaw(w, name, string(b64))
		return
	}

	// 3) 无样本：空壳
	h.misses.Add(1)
	h.logf("warn", "接口无样本，返回空壳: %s", name)
	h.writeEnvelopeRaw(w, name, `{"Error":null,"Result":null}`)
}

// serveRPC 处理 POST /userproxy：方法名从请求体里取（前端把整条信封发到这里）。
func (h *host) serveRPC(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	name := methodFromBody(string(body))
	h.logf("info", "rpc 请求 %s %s?%s ct=%s len=%d xhr=%q body=%s",
		r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), len(body),
		r.Header.Get("X-Requested-With"), clip(string(body), 200))
	if name == "" {
		h.logf("warn", "rpc 无法解析方法名，body=%s", clip(string(body), 240))
		h.writeEnvelopeRaw(w, "unknown", `{"Error":null,"Result":null}`)
		return
	}
	if !validName(name) {
		h.writeEnvelopeRaw(w, "bad", `{"Error":null,"Result":null}`)
		return
	}
	if len(body) > 0 {
		h.logf("info", "rpc %s body=%s", name, clip(string(body), 240))
	}
	dir := filepath.Join(h.root, "api")
	if raw, err := os.ReadFile(filepath.Join(dir, name+".json")); err == nil {
		h.hits.Add(1)
		h.writeEnvelopeRaw(w, name, string(raw))
		return
	}
	if raw, err := os.ReadFile(filepath.Join(dir, name+".gz.b64")); err == nil {
		h.hits.Add(1)
		b64, _ := json.Marshal(strings.TrimSpace(string(raw)))
		h.writeEnvelopeRaw(w, name, string(b64))
		return
	}
	h.misses.Add(1)
	h.logf("warn", "接口无样本，返回空壳: %s", name)
	h.writeEnvelopeRaw(w, name, `{"Error":null,"Result":null}`)
}

// methodFromBody 从 RPC 信封里取方法名：
// 线上形状是 [1,null,"PublicProxyApi","<Method>","<form 串>"]，
// 方法名就是 "PublicProxyApi" 之后的那一个字符串。
func methodFromBody(s string) string {
	const api = `"PublicProxyApi"`
	i := strings.Index(s, api)
	if i < 0 {
		return ""
	}
	rest := s[i+len(api):]
	q1 := strings.Index(rest, `"`)
	if q1 < 0 {
		return ""
	}
	rest = rest[q1+1:]
	q2 := strings.Index(rest, `"`)
	if q2 < 0 {
		return ""
	}
	return rest[:q2]
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (h *host) writeEnvelopeRaw(w http.ResponseWriter, method, inner string) {
	corr := fmt.Sprintf("00000000-0000-4000-8000-%012d", h.seq.Add(1))
	body := fmt.Sprintf(`[-1,{"CorrelationId":%q},true,%s]`, corr, inner)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Repubg-Method", method)
	_, _ = w.Write([]byte(body))
}

// serveStatic 的查找顺序：本地覆盖桶 local（回填的缺失资源）→ front → images。
// 真正未命中时：带扩展名的按扩展名下发本地占位（绝不回 index.html，否则 JSON/JS/图片会拿到 HTML），
// 无扩展名的才当作 SPA 路由回落 index.html。
func (h *host) serveStatic(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if p == "" || p == "/" {
		p = "/index.html"
	}
	if fp, ok := h.resolve("local", p); ok {
		h.hits.Add(1)
		h.writeFile(w, r, fp)
		return
	}
	order := []string{"front", "images"}
	if strings.Contains(strings.ToLower(r.Host), "images") {
		order[0], order[1] = order[1], order[0]
	}
	for _, bucket := range order {
		if fp, ok := h.resolve(bucket, p); ok {
			h.hits.Add(1)
			if !strings.Contains(p, "item-icons") {
				h.logf("info", "静态 %s -> %s", p, bucket)
			}
			h.writeFile(w, r, fp)
			return
		}
	}
	// 物品图标：官方图床本地不可达，按物品 Quality 生成彩色占位图（不计未命中、不刷屏）。
	if b, ok := h.itemIconStub(p); ok {
		h.stubs.Add(1)
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Header().Set("X-Repubg-Resource", "item-icon")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
		return
	}
	h.misses.Add(1)
	h.logf("warn", "静态未命中 %s（Host=%s）", p, r.Host)
	if ext := strings.ToLower(path.Ext(p)); ext != "" && ext != ".html" && ext != ".htm" {
		h.writeStub(w, r, ext)
		return
	}
	// 前端路由兜底：未知路径可能是 SPA 路由，返回 index.html
	if fp, ok := h.resolve("front", "/index.html"); ok {
		h.hits.Add(1)
		h.writeFile(w, r, fp)
		return
	}
	http.NotFound(w, r)
}

var (
	stubPNGBytes  = buildStubPNG()
	stubJSONBytes = []byte("{}")
	stubSVGBytes  = []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"></svg>`)
	stubJSCode    = []byte("/* repubg local stub */\n")
)

func buildStubPNG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}

// 物品图标占位：官方图床（image-server-api.pubg.io）在本地环境拿不到，
// 仓库/卡池的格子需要一张有颜色的图才看得见物品。
// 颜色按物品 Quality（0..10）给，取自 GetItemStaticDatasGzipped 的 Quality 列。
var qualityPalette = [11][3]uint8{
	{96, 100, 108},
	{130, 134, 142},
	{86, 168, 92},
	{70, 150, 200},
	{72, 128, 220},
	{156, 96, 216},
	{214, 156, 52},
	{232, 200, 70},
	{224, 104, 70},
	{206, 72, 104},
	{255, 132, 48},
}

var (
	qualityOnce sync.Once
	qualityPNGs [11][]byte
)

func qualityPNGBytes(q int) []byte {
	qualityOnce.Do(func() {
		for i := range qualityPNGs {
			qualityPNGs[i] = buildQualityPNG(i)
		}
	})
	if q < 0 || q > 10 {
		q = 0
	}
	return qualityPNGs[q]
}

// buildQualityPNG 生成 128×128 的纯色底 + 深色描边占位图。
func buildQualityPNG(q int) []byte {
	const n = 128
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	base := qualityPalette[q]
	shade := func(k float64) (c color.NRGBA) {
		r := uint8(float64(base[0]) * k)
		g := uint8(float64(base[1]) * k)
		b := uint8(float64(base[2]) * k)
		return color.NRGBA{R: r, G: g, B: b, A: 255}
	}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			c := shade(0.55)
			if y >= 4 && y < n-4 && x >= 4 && x < n-4 {
				c = shade(0.72)
			}
			if x+y > 150 && y >= 4 && y < n-4 && x >= 4 && x < n-4 {
				c = shade(0.92)
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return stubPNGBytes
	}
	return buf.Bytes()
}

// itemIconStub 若路径是物品图标（/item-icons/<数字>.png、/item-large/<数字>.png），
// 或藏匿处箱子的主物品横幅（/images/weapons/banner/<数字>.png、/contraband-banner/<数字>.png），
// 按物品品质回一张本地生成占位图；藏匿处通用背景 contraband_bg.jpg 回一张深色渐变图。
// 不是这些路径返回 false。命中时不写日志、不查磁盘，避免藏匿处 100+ 张卡串行等图。
func (h *host) itemIconStub(urlPath string) ([]byte, bool) {
	lower := strings.ToLower(urlPath)
	if strings.Contains(lower, "/images/wsus/images/contraband/contraband_bg.") {
		return contrabandBgPNGBytes(), true
	}
	isIcon := strings.Contains(lower, "/item-icons/") ||
		strings.Contains(lower, "/item-large/") ||
		strings.Contains(lower, "/images/weapons/banner/") ||
		strings.Contains(lower, "/contraband-banner/")
	if !isIcon {
		return nil, false
	}
	base := path.Base(urlPath)
	if !strings.HasSuffix(lower, ".png") {
		return nil, false
	}
	num := strings.TrimSuffix(base, base[strings.LastIndex(base, "."):])
	for _, c := range num {
		if c < '0' || c > '9' {
			return nil, false
		}
	}
	if num == "" {
		return nil, false
	}
	st := h.itemStaticOf("itemdesc." + num)
	return qualityPNGBytes(st.Quality), true
}

var (
	contrabandBgOnce sync.Once
	contrabandBgPNG  []byte
)

// contrabandBgPNGBytes 藏匿处卡片通用背景（UseCustomBackground=false 时引用
// /images/wsus/images/contraband/contraband_bg.jpg，本地没有原图）。
func contrabandBgPNGBytes() []byte {
	contrabandBgOnce.Do(func() {
		const w, hgt = 512, 288
		img := image.NewNRGBA(image.Rect(0, 0, w, hgt))
		for y := 0; y < hgt; y++ {
			for x := 0; x < w; x++ {
				t := float64(x)/float64(w)*0.5 + float64(y)/float64(hgt)*0.5
				r := uint8(26 + 30*t)
				g := uint8(28 + 26*t)
				b := uint8(34 + 24*t)
				// 右下角一条暗橙色斜带，避免整张纯黑看不出是背景
				if d := float64(x)/float64(w) + float64(y)/float64(hgt); d > 1.25 && d < 1.55 {
					r, g, b = 150, 92, 36
				}
				img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			contrabandBgPNG = stubPNGBytes
			return
		}
		contrabandBgPNG = buf.Bytes()
	})
	return contrabandBgPNG
}

// writeStub 按扩展名下发布地占位资源（1x1 透明 PNG / 空 JSON / 空脚本 / 空样式 …）。
func (h *host) writeStub(w http.ResponseWriter, r *http.Request, ext string) {
	// 物品图标：按 Quality 给一张有颜色的本地占位图（仓库/卡池格子可见）。
	if b, ok := h.itemIconStub(r.URL.Path); ok {
		h.stubs.Add(1)
		h.logf("info", "物品图标占位 %s", r.URL.Path)
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Repubg-Resource", "item-icon")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(b)
		return
	}
	ct := "application/octet-stream"
	body := []byte{}
	switch ext {
	case ".png", ".ico", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
		body, ct = stubPNGBytes, "image/png"
	case ".json", ".map", ".geojson":
		body, ct = stubJSONBytes, "application/json; charset=utf-8"
	case ".js", ".mjs":
		body, ct = stubJSCode, "application/javascript; charset=utf-8"
	case ".css":
		body, ct = stubJSCode, "text/css; charset=utf-8"
	case ".svg":
		body, ct = stubSVGBytes, "image/svg+xml"
	case ".woff":
		ct = "font/woff"
	case ".woff2":
		ct = "font/woff2"
	case ".ttf":
		ct = "font/ttf"
	case ".otf":
		ct = "font/otf"
	case ".txt", ".xml", ".html", ".htm":
		ct = "text/plain; charset=utf-8"
	}
	h.stubs.Add(1)
	h.logf("info", "静态本地占位 %s（%s）", r.URL.Path, ext)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Repubg-Resource", "stub")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// resolve 把 URL 路径映射到磁盘文件，拒绝任何越界。
//
// images 桶里存的是「版本目录」：<images>/<ver>/item-icons/1708003.png …，
// 而前端拿到的 URL 是 /image/dev/<ver>/item-icons/1708003.png（或 /image/pc/<ver>/…），
// 所以先把 /image/<dev|pc|live>/ 前缀剥掉再找。
func (h *host) resolve(bucket, urlPath string) (string, bool) {
	clean := sanitizePath(urlPath)
	if fp, ok := statFile(filepath.Join(h.root, bucket, filepath.FromSlash(clean))); ok {
		return fp, true
	}
	if bucket == "images" {
		for _, prefix := range []string{"/image/dev/", "/image/pc/", "/image/live/"} {
			if len(clean) > len(prefix) && strings.EqualFold(clean[:len(prefix)], prefix) {
				if fp, ok := statFile(filepath.Join(h.root, bucket, filepath.FromSlash(clean[len(prefix):]))); ok {
					return fp, true
				}
			}
		}
	}
	return "", false
}

func sanitizePath(urlPath string) string {
	clean := strings.ReplaceAll(urlPath, "\\", "/")
	for strings.Contains(clean, "..") {
		clean = strings.ReplaceAll(clean, "..", "")
	}
	return strings.TrimPrefix(path.Clean("/"+clean), "/")
}

func statFile(fp string) (string, bool) {
	if st, err := os.Stat(fp); err == nil && st.IsDir() {
		fp = filepath.Join(fp, "index.html")
	}
	if st, err := os.Stat(fp); err == nil && !st.IsDir() {
		return fp, true
	}
	return "", false
}

func (h *host) writeFile(w http.ResponseWriter, r *http.Request, fp string) {
	f, err := os.Open(fp)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(filepath.Ext(fp))
	if ct := mime.TypeByExtension(ext); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if ext == ".html" || ext == ".htm" {
		w.Header().Set("Cache-Control", "no-store")
	} else {
		// 静态资源（图片/字体/前端 JS chunk）允许 Coherent 磁盘缓存 1 小时。
		// 之前只有 Last-Modified、没有 Cache-Control，Chromium 启发式缓存不可控（有的图一直不重新验证，
		// 改了文件客户端也是旧图）；给 1 小时 max-age：同一次会话里反复进藏匿处/仓库走 CohCache 不再
		// 逐张 800+ 回源，过了一小时又会带 If-Modified-Since 回来校验（ServeContent 会 304）。
		w.Header().Set("Cache-Control", "public, max-age=3600")
	}
	http.ServeContent(w, r, filepath.Base(fp), st.ModTime(), f)
}

func validName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
