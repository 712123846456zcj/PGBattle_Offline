package webhost

// drawmode_persist.go — GM「总抽取模式 + 默认模式出金率」落盘、启动加载与热重载。
//
// 落盘位置：<root 的上一级>/gm-crate-mode.json（root 是 web 目录，与 serverDone 同级）。
//   - GM 页面保存（SetDrawMode）→ 立刻写盘并即时生效；
//   - 启动时 loadDrawMode 读回；
//   - 外部直接改这个文件 → 每次开箱前 reloadDrawModeIfChanged 按 mtime 发现变化后热重载（不用重启服务端）。

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type drawModeFile struct {
	Mode     string  `json:"mode"`
	Target   string  `json:"target"`
	GoldRate float64 `json:"goldRate"`
}

func (h *host) drawModePath() string {
	return filepath.Join(filepath.Dir(filepath.Clean(h.root)), "gm-crate-mode.json")
}

// loadDrawMode 启动时读回上次保存的抽取模式（读不到就保持 default）。
func (h *host) loadDrawMode() {
	p := h.drawModePath()
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var f drawModeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		h.logf("warn", "GM 抽取模式文件解析失败: %v", err)
		return
	}
	if f.Mode == "" {
		return
	}
	if err := h.SetDrawMode(f.Mode, f.Target, f.GoldRate); err == nil {
		h.logf("info", "GM 抽取模式已从文件恢复: %s（%s）出金率 %.1f%%", f.Mode, f.Target, f.GoldRate*100)
	}
	if st, err := os.Stat(p); err == nil {
		h.drawModeMtime = st.ModTime()
	}
}

// reloadDrawModeIfChanged 开箱前检查 gm-crate-mode.json 的 mtime：变了就重读并热重载。
// 外部编辑器 / 脚本改文件后立即生效，GM 页面刷新也能看到新值。
func (h *host) reloadDrawModeIfChanged() {
	p := h.drawModePath()
	st, err := os.Stat(p)
	if err != nil {
		return
	}
	h.drawModeMtimeMu.Lock()
	last := h.drawModeMtime
	h.drawModeMtimeMu.Unlock()
	if st.ModTime().Equal(last) {
		return
	}
	h.drawModeMtimeMu.Lock()
	h.drawModeMtime = st.ModTime()
	h.drawModeMtimeMu.Unlock()
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var f drawModeFile
	if err := json.Unmarshal(raw, &f); err != nil {
		h.logf("warn", "GM 抽取模式文件热重载失败: %v", err)
		return
	}
	if f.Mode == "" {
		return
	}
	if err := h.applyDrawMode(f.Mode, f.Target, f.GoldRate); err == nil {
		h.logf("info", "GM 抽取模式热重载 → %s（%s）出金率 %.1f%%", f.Mode, f.Target, f.GoldRate*100)
	}
}

// saveDrawMode 把当前模式写盘（best-effort，失败只记日志），并记下 mtime 免得自己触发一次热重载。
func (h *host) saveDrawMode() {
	h.rollMu.Lock()
	f := drawModeFile{Mode: h.drawMode, Target: h.drawTarget, GoldRate: h.drawGoldRate}
	h.rollMu.Unlock()
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return
	}
	p := h.drawModePath()
	if err := os.WriteFile(p+".part", raw, 0o644); err != nil {
		h.logf("warn", "GM 抽取模式写盘失败: %v", err)
		return
	}
	if err := os.Rename(p+".part", p); err != nil {
		h.logf("warn", "GM 抽取模式写盘改名失败: %v", err)
		return
	}
	if st, err := os.Stat(p); err == nil {
		h.drawModeMtimeMu.Lock()
		h.drawModeMtime = st.ModTime()
		h.drawModeMtimeMu.Unlock()
	}
}
