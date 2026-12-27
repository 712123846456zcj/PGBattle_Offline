// Package config 负责外部高级配置（ServerConfig/server.json）的默认值、加载与保存。
// 约定：配置外置在主程序同目录的 ServerConfig 下，缺文件时自动生成默认配置。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	// Version 是配置结构版本，结构不兼容变更时自增。
	Version = 1
	// FileName 是配置文件名。
	FileName = "server.json"
)

type Server struct {
	GameBind       string `json:"game_bind"`        // 客户端协议监听地址
	APIBind        string `json:"api_bind"`         // GM / 运维 HTTP 监听地址
	ReadTimeoutSec int    `json:"read_timeout_sec"` // 单帧读取超时
	IdleTimeoutSec int    `json:"idle_timeout_sec"` // 空连接回收
	MaxConns       int    `json:"max_conns"`        // 并发连接上限
	MaxFrameBytes  int    `json:"max_frame_bytes"`  // 单帧上限
}

type Storage struct {
	Dir         string `json:"dir"`          // 相对主程序目录
	AutosaveSec int    `json:"autosave_sec"` // 0 表示只在退出/显式保存时落盘
}

type Log struct {
	Level string `json:"level"` // debug|info|warn|error
	Dir   string `json:"dir"`
	MaxMB int    `json:"max_mb"`
}

// Gamedata 是 ID 索引目录（tools/scripts/build_gamedata.py 生成）。
// 只给 GM 后台检索用，缺失不影响大厅。
type Gamedata struct {
	Dir string `json:"dir"`
}

// Web 是 Bro 前端静态站 + PublicProxyApi 桩的本地服务。
// 客户端大厅地址由 -LobbyUrl= 传入，把它指到这里的 bind 即可做「接入本地」验证。
type Web struct {
	Bind string `json:"bind"` // HTTP 监听地址（本地先用明文，由 mitmproxy 做 TLS 终止）
	Dir  string `json:"dir"`  // 站点根目录：front/ images/ api/
}

// Bots 是匹配补位人机（脱机对局）的配置。
type Bots struct {
	Enabled          bool     `json:"enabled"`           // false = 不生成人机名单
	Count            int      `json:"count"`             // 未设置总人口时的兼容补位数量
	Population       int      `json:"population"`        // 普通/标准模式总人口（含本地玩家）
	CasualPopulation int      `json:"casual_population"` // 休闲模式总人口（含本地玩家）
	TeamSize         int      `json:"team_size"`         // 人机队伍人数（squad=4 / duo=2 / solo=1）
	Difficulty       string   `json:"difficulty"`        // easy | normal | hard
	FillTeam         bool     `json:"fill_team"`         // 本地玩家队伍的空位也由人机填满
	Names            []string `json:"names"`             // 人机名字池
}

// Match 是匹配 → 开局（脱机处理）的配置。
type Match struct {
	DelayMs          int    `json:"delay_ms"`                     // 点开始匹配后多久进入 Gaming
	LaunchOffline    bool   `json:"launch_offline"`               // 进入 Gaming 后下发 offline 桥命令（进 POBG 离线对局）
	PushStartGame    bool   `json:"push_start_game"`              // 同时推送 StartGameConfirmed（走 joinToDedicatedServer）
	GameServerAddr   string `json:"game_server_addr"`             // PushStartGame 时下发的游戏服地址
	CasualRuntimeURL string `json:"casual_runtime_url,omitempty"` // 本机原生分房控制面；留空不启用
	ModeName         string `json:"mode_name"`                    // 默认模式名（票据里解析不出时用）
}

type Config struct {
	Version  int             `json:"version"`
	Debug    bool            `json:"debug"`
	Server   Server          `json:"server"`
	Storage  Storage         `json:"storage"`
	Log      Log             `json:"log"`
	Web      Web             `json:"web"`
	Gamedata Gamedata        `json:"gamedata"`
	Bots     Bots            `json:"bots"`
	Match    Match           `json:"match"`
	Features map[string]bool `json:"features"`
}

// defaultBotNames 是补位人机名字池（仅本地显示用，不来自官方数据）。
var defaultBotNames = []string{
	"Bot_Spartan", "Bot_Nomad", "Bot_Viper", "Bot_Kestrel", "Bot_Rook",
	"Bot_Havoc", "Bot_Juno", "Bot_Atlas", "Bot_Marlow", "Bot_Ronin",
	"Bot_Cinder", "Bot_Tundra", "Bot_Echo", "Bot_Pilot", "Bot_Quill",
	"Bot_Sable", "Bot_Grove", "Bot_Bolt", "Bot_Drift", "Bot_Harbor",
	"Bot_Iron", "Bot_Jinx", "Bot_Knox", "Bot_Lumen", "Bot_Mirage",
	"Bot_Nyx", "Bot_Orbit", "Bot_Pike", "Bot_Quartz", "Bot_Ridge",
	"Bot_Solace", "Bot_Talon", "Bot_Umbra", "Bot_Vesper", "Bot_Warden",
	"Bot_Xeno", "Bot_Yukon", "Bot_Zephyr", "Bot_Bastion", "Bot_Comet",
}

// Default 返回一份可直接运行的默认配置。
func Default() *Config {
	return &Config{
		Version: Version,
		Debug:   false,
		Server: Server{
			GameBind:       "0.0.0.0:27015",
			APIBind:        "127.0.0.1:27016",
			ReadTimeoutSec: 30,
			IdleTimeoutSec: 60,
			MaxConns:       512,
			MaxFrameBytes:  65536,
		},
		Storage:  Storage{Dir: "db", AutosaveSec: 30},
		Log:      Log{Level: "info", Dir: "logs", MaxMB: 16},
		Web:      Web{Bind: "127.0.0.1:28080", Dir: "web"},
		Gamedata: Gamedata{Dir: "gamedata"},
		Bots: Bots{
			Enabled:          true,
			Count:            20,
			Population:       100,
			CasualPopulation: 20,
			TeamSize:         4,
			Difficulty:       "normal",
			FillTeam:         true,
			Names:            defaultBotNames,
		},
		Match: Match{
			DelayMs:        2500,
			LaunchOffline:  false,
			PushStartGame:  false,
			GameServerAddr: "127.0.0.1:27015",
			ModeName:       "official",
		},
		Features: map[string]bool{
			"autosave":  true,
			"hex_trace": true,
			"api":       true,
			"gm_api":    true,
			"game_sock": true,
			"web":       true,
		},
	}
}

// Path 返回 cfgDir 下的配置文件路径。
func Path(cfgDir string) string { return filepath.Join(cfgDir, FileName) }

// Load 读取配置；文件不存在时写入默认配置并返回。返回值 cfgPath 便于日志打印。
func Load(cfgDir string) (cfg *Config, cfgPath string, created bool, err error) {
	cfgPath = Path(cfgDir)
	raw, rerr := os.ReadFile(cfgPath)
	if rerr != nil {
		if !errors.Is(rerr, os.ErrNotExist) {
			return nil, cfgPath, false, rerr
		}
		cfg = Default()
		if serr := Save(cfg, cfgPath); serr != nil {
			return nil, cfgPath, false, fmt.Errorf("写默认配置失败: %w", serr)
		}
		return cfg, cfgPath, true, nil
	}
	cfg = Default()
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, cfgPath, false, fmt.Errorf("解析 %s 失败: %w", cfgPath, err)
	}
	cfg.applyDefaults()
	return cfg, cfgPath, false, nil
}

// Save 原子写入配置（临时文件 + rename）。
func Save(cfg *Config, cfgPath string) error {
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, cfgPath)
}

func (c *Config) applyDefaults() {
	d := Default()
	if c.Server.GameBind == "" {
		c.Server.GameBind = d.Server.GameBind
	}
	if c.Server.APIBind == "" {
		c.Server.APIBind = d.Server.APIBind
	}
	if c.Server.ReadTimeoutSec <= 0 {
		c.Server.ReadTimeoutSec = d.Server.ReadTimeoutSec
	}
	if c.Server.IdleTimeoutSec <= 0 {
		c.Server.IdleTimeoutSec = d.Server.IdleTimeoutSec
	}
	if c.Server.MaxConns <= 0 {
		c.Server.MaxConns = d.Server.MaxConns
	}
	if c.Server.MaxFrameBytes <= 0 {
		c.Server.MaxFrameBytes = d.Server.MaxFrameBytes
	}
	if c.Storage.Dir == "" {
		c.Storage.Dir = d.Storage.Dir
	}
	if c.Log.Dir == "" {
		c.Log.Dir = d.Log.Dir
	}
	if c.Log.Level == "" {
		c.Log.Level = d.Log.Level
	}
	if c.Log.MaxMB <= 0 {
		c.Log.MaxMB = d.Log.MaxMB
	}
	if c.Web.Bind == "" {
		c.Web.Bind = d.Web.Bind
	}
	if c.Web.Dir == "" {
		c.Web.Dir = d.Web.Dir
	}
	if c.Gamedata.Dir == "" {
		c.Gamedata.Dir = d.Gamedata.Dir
	}
	if c.Features == nil {
		c.Features = d.Features
	}
	if c.Bots.TeamSize <= 0 {
		c.Bots.TeamSize = d.Bots.TeamSize
	}
	if c.Bots.Difficulty == "" {
		c.Bots.Difficulty = d.Bots.Difficulty
	}
	if len(c.Bots.Names) == 0 {
		c.Bots.Names = d.Bots.Names
	}
	if c.Bots.Count < 0 {
		c.Bots.Count = 0
	}
	if c.Match.DelayMs < 0 {
		c.Match.DelayMs = d.Match.DelayMs
	}
	if c.Match.GameServerAddr == "" {
		c.Match.GameServerAddr = d.Match.GameServerAddr
	}
	if c.Match.ModeName == "" {
		c.Match.ModeName = d.Match.ModeName
	}
}

func (c *Config) ReadTimeout() time.Duration {
	return time.Duration(c.Server.ReadTimeoutSec) * time.Second
}

func (c *Config) IdleTimeout() time.Duration {
	return time.Duration(c.Server.IdleTimeoutSec) * time.Second
}

// Enabled 查询功能开关，未声明视为关闭。
func (c *Config) Enabled(name string) bool {
	if c == nil {
		return false
	}
	return c.Features[name]
}
