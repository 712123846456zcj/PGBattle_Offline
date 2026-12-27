// repubg-local：PUBG 本地服务端模拟（协议研究用）。
// 入口只负责装配：配置 → 日志 → 存档 → game 监听 + GM HTTP。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"repubg.local/server/internal/config"
	"repubg.local/server/internal/crate"
	"repubg.local/server/internal/gamedata"
	"repubg.local/server/internal/httpapi"
	"repubg.local/server/internal/logx"
	"repubg.local/server/internal/player"
	"repubg.local/server/internal/session"
	"repubg.local/server/internal/store"
	"repubg.local/server/internal/webhost"
)

const (
	appName = "repubg-local"
	version = "1.0.0-beta"
)

func main() {
	var (
		cfgFlag   = flag.String("config", "ServerConfig", "配置目录（相对主程序目录，或绝对路径）")
		gameBind  = flag.String("game-bind", "", "覆盖 game_bind")
		apiBind   = flag.String("api-bind", "", "覆盖 api_bind")
		selfcheck = flag.Bool("selfcheck", false, "执行自检后退出")
		showVer   = flag.Bool("version", false, "打印版本后退出")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("%s %s (%s %s/%s, go %s)\n", appName, version, runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.Version())
		return
	}
	if *selfcheck {
		if err := runSelfCheck(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "自检失败:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(*cfgFlag, *gameBind, *apiBind); err != nil {
		fmt.Fprintln(os.Stderr, appName+" 启动失败:", err)
		os.Exit(1)
	}
}

func baseDir() string {
	exe, err := os.Executable()
	if err != nil {
		wd, _ := os.Getwd()
		return wd
	}
	return filepath.Dir(exe)
}

func run(cfgDir, gameOverride, apiOverride string) error {
	root := baseDir()
	if !filepath.IsAbs(cfgDir) {
		cfgDir = filepath.Join(root, cfgDir)
	}

	cfg, cfgPath, created, err := config.Load(cfgDir)
	if err != nil {
		return err
	}
	var casualRuntime webhost.CasualRuntime
	if cfg.Enabled("web") && cfg.Match.CasualRuntimeURL != "" {
		casualRuntime, err = newCasualRuntime(cfg.Match.CasualRuntimeURL)
		if err != nil {
			return err
		}
	}
	if gameOverride != "" {
		cfg.Server.GameBind = gameOverride
	}
	if apiOverride != "" {
		cfg.Server.APIBind = apiOverride
	}

	logPath := filepath.Join(root, cfg.Log.Dir, appName+".log")
	if filepath.IsAbs(cfg.Log.Dir) {
		logPath = filepath.Join(cfg.Log.Dir, appName+".log")
	}
	log, err := logx.New(logPath, logx.ParseLevel(cfg.Log.Level), cfg.Log.MaxMB)
	if err != nil {
		return fmt.Errorf("创建日志失败: %w", err)
	}
	defer log.Close()

	log.Infof("==== %s %s 启动 ====", appName, version)
	log.Infof("根目录 %s", root)
	if created {
		log.Infof("已生成默认配置 %s", cfgPath)
	} else {
		log.Infof("已载入配置 %s", cfgPath)
	}

	dbDir := cfg.Storage.Dir
	if !filepath.IsAbs(dbDir) {
		dbDir = filepath.Join(root, dbDir)
	}
	db, err := store.Open(dbDir)
	if err != nil {
		return fmt.Errorf("打开存档失败: %w", err)
	}
	log.Infof("存档 %s（账号 %d）", db.Path(), db.Count())

	gdataDir := cfg.Gamedata.Dir
	if !filepath.IsAbs(gdataDir) {
		gdataDir = filepath.Join(root, gdataDir)
	}
	gdata := gamedata.New(gdataDir)
	log.Infof("ID 索引 %s", gdata.Dir())

	players, err := player.Open(filepath.Join(root, cfg.Storage.Dir, "players"))
	if err != nil {
		return fmt.Errorf("打开玩家存档目录失败: %w", err)
	}
	log.Infof("玩家存档 %s", players.Dir())

	registerOpcodes()
	sm := session.NewManager()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	gln, err := net.Listen("tcp", cfg.Server.GameBind)
	if err != nil {
		return fmt.Errorf("game 监听 %s 失败: %w", cfg.Server.GameBind, err)
	}
	g := newGate(cfg, log, sm, version)

	var wg = make(chan error, 3)
	go func() { wg <- g.serve(ctx, gln) }()
	listeners := 1

	// 站点目录 & 卡池概率表（webhost 开箱和 GM 抽卡共用一份）
	webDir := cfg.Web.Dir
	if !filepath.IsAbs(webDir) {
		webDir = filepath.Join(root, webDir)
	}
	crates, cerr := crate.Load(filepath.Join(webDir, "api"))
	if cerr != nil {
		log.Warnf("卡池概率表加载失败: %v（开箱/抽卡不可用）", cerr)
		crates = nil
	} else {
		log.Infof("卡池概率表已载入：%d 个箱子", crates.Count())
	}

	// 先建站点处理器：GM 页面需要它的命令通道去驱动游戏内的原生桥。
	var bridge webhost.Bridge
	var webHandler http.Handler
	if cfg.Enabled("web") {
		webHandler, bridge = webhost.NewWithBridge(webhost.Options{
			Root:          webDir,
			Version:       version,
			Log:           log,
			Players:       players,
			Gamedata:      gdata,
			Crates:        crates,
			CasualRuntime: casualRuntime,
			Match: webhost.MatchOptions{
				DelayMs:          cfg.Match.DelayMs,
				LaunchOffline:    cfg.Match.LaunchOffline,
				PushStartGame:    cfg.Match.PushStartGame,
				GameServerAddr:   cfg.Match.GameServerAddr,
				ModeName:         cfg.Match.ModeName,
				BotsEnabled:      cfg.Bots.Enabled,
				BotsCount:        cfg.Bots.Count,
				Population:       cfg.Bots.Population,
				CasualPopulation: cfg.Bots.CasualPopulation,
				BotsTeamSize:     cfg.Bots.TeamSize,
				BotDifficulty:    cfg.Bots.Difficulty,
				FillTeam:         cfg.Bots.FillTeam,
				BotNames:         cfg.Bots.Names,
			},
		})
		log.Infof("站点根 %s", webDir)
		if casualRuntime == nil {
			log.Infof("休闲匹配：未配置原生分房控制面")
		} else {
			log.Infof("休闲匹配：原生分房控制面已配置（由运行端确认房间就绪）")
		}
		log.Infof("匹配/人机：延迟 %dms 脱机对局=%v 人机=%v×%d 难度=%s 填队=%v",
			cfg.Match.DelayMs, cfg.Match.LaunchOffline, cfg.Bots.Enabled, cfg.Bots.Count, cfg.Bots.Difficulty, cfg.Bots.FillTeam)
	}

	if cfg.Enabled("api") {
		h := httpapi.New(httpapi.Deps{
			DB:       db,
			Cfg:      cfg,
			Log:      log,
			Sessions: sm,
			Started:  time.Now(),
			Version:  version,
			CfgPath:  cfgPath,
			Players:  players,
			Gamedata: gdata,
			Crates:   crates,
			WebDir:   webDir,
			Bridge:   bridge,
			DrawCtl:  bridge,
		})
		go func() { wg <- httpapi.Serve(ctx, cfg.Server.APIBind, h, log) }()
		listeners++
	}

	if webHandler != nil {
		go func() { wg <- httpapi.ServeNamed(ctx, "web", cfg.Web.Bind, webHandler, log) }()
		listeners++
		log.Infof("大厅站监听 %s", cfg.Web.Bind)
	}

	if cfg.Enabled("autosave") && cfg.Storage.AutosaveSec > 0 {
		go autosave(ctx, db, log, time.Duration(cfg.Storage.AutosaveSec)*time.Second)
	}

	<-ctx.Done()
	log.Infof("收到退出信号，开始收尾")
	n := sm.CloseAll()
	log.Infof("关闭客户端连接 %d 条", n)
	if err := db.Save(); err != nil {
		log.Errorf("退出落盘失败: %v", err)
	}
	// 等两个监听 goroutine 退出（最多 3s）
	done := make(chan struct{})
	go func() {
		for i := 0; i < listeners; i++ {
			select {
			case err := <-wg:
				if err != nil && !errors.Is(err, net.ErrClosed) {
					log.Warnf("监听退出: %v", err)
				}
			case <-time.After(3 * time.Second):
				return
			}
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	log.Infof("==== 已停止 ====")
	return nil
}

func autosave(ctx context.Context, db *store.DB, log *logx.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := db.Flush(); err != nil {
				log.Errorf("自动保存失败: %v", err)
			}
		}
	}
}
