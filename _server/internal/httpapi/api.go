// Package httpapi 是 GM / 运维 HTTP 接口：健康检查、账号管理、在线会话、GM 命令入口。
// 默认只监听 127.0.0.1（见 ServerConfig/server.json），对外暴露前请自行改 api_bind。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"repubg.local/server/internal/config"
	"repubg.local/server/internal/crate"
	"repubg.local/server/internal/gamedata"
	"repubg.local/server/internal/logx"
	"repubg.local/server/internal/player"
	"repubg.local/server/internal/session"
	"repubg.local/server/internal/store"
)

type Deps struct {
	DB       *store.DB
	Cfg      *config.Config
	Log      *logx.Logger
	Sessions *session.Manager
	Started  time.Time
	Version  string
	CfgPath  string
	Players  *player.Store
	Gamedata *gamedata.Index
	Crates   *crate.Table
	// WebDir 是站点根目录（含 api/GetCurrencyStaticDatas.json 等静态样本），GM 页用来
	// 列出货币 ID（发币下拉框）。
	WebDir string

	// Bridge 是游戏内页面的命令通道（webhost.Bridge），用于 GM 下发原生桥命令。
	Bridge interface {
		Enqueue(map[string]any) (int, error)
	}
	// DrawCtl 是 GM「总抽取模式」的读写口（webhost.Bridge 实现）。为空时卡池配置侧边栏
	// 只能看概率表、改不了抽取模式。
	DrawCtl interface {
		DrawMode() (mode, target string, goldRate float64)
		SetDrawMode(mode, target string, goldRate float64) error
	}
}

type api struct{ Deps }

func New(d Deps) http.Handler {
	a := &api{Deps: d}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("GET /api/v1/status", a.status)
	mux.HandleFunc("GET /api/v1/accounts", a.listAccounts)
	mux.HandleFunc("POST /api/v1/accounts", a.createAccount)
	mux.HandleFunc("GET /api/v1/accounts/{id}", a.getAccount)
	mux.HandleFunc("PATCH /api/v1/accounts/{id}", a.patchAccount)
	mux.HandleFunc("DELETE /api/v1/accounts/{id}", a.deleteAccount)
	mux.HandleFunc("GET /api/v1/sessions", a.listSessions)
	mux.HandleFunc("GET /api/v1/players", a.listSaves)
	mux.HandleFunc("GET /api/v1/players/{id}", a.getSave)
	mux.HandleFunc("PUT /api/v1/players/{id}", a.putSave)
	mux.HandleFunc("POST /api/v1/players/{id}/mail", a.postMail)
	mux.HandleFunc("POST /api/v1/players/{id}/items", a.giveItem)
	mux.HandleFunc("POST /api/v1/players/{id}/currency", a.giveCurrency)
	mux.HandleFunc("POST /api/v1/players/{id}/grantall", a.grantAll)
	mux.HandleFunc("GET /api/v1/crates", a.listCrates)
	mux.HandleFunc("GET /api/v1/currencies", a.listCurrencies)
	mux.HandleFunc("GET /api/v1/crates/{id}", a.getCrate)
	mux.HandleFunc("GET /api/v1/crate-mode", a.getCrateMode)
	mux.HandleFunc("POST /api/v1/crate-mode", a.setCrateMode)
	mux.HandleFunc("POST /api/v1/broadcast/mail", a.postBroadcastMail)
	mux.HandleFunc("GET /api/v1/gamedata/stats", a.gamedataStats)
	mux.HandleFunc("GET /api/v1/gamedata/search", a.gamedataSearch)
	mux.HandleFunc("POST /api/v1/game/action", a.gameAction)
	mux.HandleFunc("GET /gm", a.gmPage)
	mux.HandleFunc("POST /api/v1/gm/{cmd}", a.gm)
	return a.logMiddleware(mux)
}

func (a *api) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		defer func() {
			if rec := recover(); rec != nil {
				a.Log.Errorf("http panic %s %s: %v", r.Method, r.URL.Path, rec)
				writeErr(w, http.StatusInternalServerError, "内部错误")
			}
			a.Log.Debugf("http %s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Microsecond))
		}()
		next.ServeHTTP(w, r)
	})
}

// Serve 启动 HTTP 服务并在 ctx 结束时优雅关闭。
func Serve(ctx context.Context, addr string, h http.Handler, log *logx.Logger) error {
	return ServeNamed(ctx, "api", addr, h, log)
}

// ServeNamed 与 Serve 相同，但日志里用 name 区分是哪个监听（api / web）。
func ServeNamed(ctx context.Context, name, addr string, h http.Handler, log *logx.Logger) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%s 监听 %s 失败: %w", name, addr, err)
	}
	log.Infof("%s 监听 http://%s", name, ln.Addr())

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
		shctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shctx)
		return nil
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (a *api) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"uptime":  time.Since(a.Started).Round(time.Second).String(),
		"version": a.Version,
	})
}

func (a *api) status(w http.ResponseWriter, r *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"version":   a.Version,
		"started":   a.Started,
		"uptime":    time.Since(a.Started).Round(time.Second).String(),
		"cfg_path":  a.CfgPath,
		"game_bind": a.Cfg.Server.GameBind,
		"api_bind":  a.Cfg.Server.APIBind,
		"accounts":  a.DB.Count(),
		"db_dirty":  a.DB.Dirty(),
		"sessions": map[string]any{
			"online": a.Sessions.Count(),
			"peak":   a.Sessions.Peak(),
			"total":  a.Sessions.Total(),
		},
		"runtime": map[string]any{
			"goroutines": runtime.NumGoroutine(),
			"heap_mb":    float64(ms.HeapAlloc) / (1 << 20),
			"go":         runtime.Version(),
		},
	})
}

func (a *api) listAccounts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": a.DB.List(), "total": a.DB.Count()})
}

func (a *api) createAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Nickname string `json:"nickname"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	acc, err := a.DB.Create(req.Username, req.Nickname)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, store.ErrNameTaken) {
			code = http.StatusConflict
		}
		writeErr(w, code, err.Error())
		return
	}
	a.Log.Infof("账号创建 id=%d user=%s", acc.ID, acc.Username)
	writeJSON(w, http.StatusCreated, acc)
}

func (a *api) getAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	acc, err := a.DB.ByID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (a *api) patchAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var req struct {
		Nickname *string        `json:"nickname"`
		Banned   *bool          `json:"banned"`
		SteamID  *string        `json:"steam_id"`
		Data     map[string]any `json:"data"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	acc, err := a.DB.Update(id, func(x *store.Account) error {
		if req.Nickname != nil {
			x.Nickname = *req.Nickname
		}
		if req.Banned != nil {
			x.Banned = *req.Banned
		}
		if req.SteamID != nil {
			x.SteamID = *req.SteamID
		}
		if req.Data != nil {
			if x.Data == nil {
				x.Data = map[string]any{}
			}
			for k, v := range req.Data {
				x.Data[k] = v
			}
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (a *api) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if err := a.DB.Delete(id); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (a *api) listSessions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": a.Sessions.List()})
}

// gm 是最小 GM 命令分发：当前提供运维实用命令，玩法命令随模块接入逐步注册。
func (a *api) gm(w http.ResponseWriter, r *http.Request) {
	cmd := strings.ToLower(strings.TrimSpace(r.PathValue("cmd")))
	arg := strings.TrimSpace(r.URL.Query().Get("arg"))

	switch cmd {
	case "ping":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pong": time.Now()})
	case "save":
		if err := a.DB.Save(); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "accounts": a.DB.Count()})
	case "accounts.count":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": a.DB.Count()})
	case "sessions.list":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": a.Sessions.List()})
	case "opcodes":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusNotFound, "未知 GM 命令: "+cmd+"（arg="+arg+"）")
	}
}

func parseID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "id 必须是整数")
		return 0, false
	}
	return id, true
}

func decode(r *http.Request, dst any) error {
	defer r.Body.Close()
	// 16MB：全服装存档（~11300 件物品）序列化后约 2.4MB，PUT /players/{id} 覆盖写需要这个量级。
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("请求体解析失败: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}
