package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"repubg.local/server/internal/config"
	"repubg.local/server/internal/gameproto"
	"repubg.local/server/internal/httpapi"
	"repubg.local/server/internal/logx"
	"repubg.local/server/internal/session"
	"repubg.local/server/internal/store"
	"repubg.local/server/internal/webhost"
)

// runSelfCheck 在不占端口、不写项目目录的前提下验证各层可工作。
func runSelfCheck(out io.Writer) error {
	dir, err := os.MkdirTemp("", "repubg-selfcheck-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	p := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	p("[selfcheck] 临时目录 %s", dir)

	// 1) 配置：缺文件生成默认 → 改值 → 保存 → 重载
	cfgDir := filepath.Join(dir, "ServerConfig")
	cfg, cfgPath, created, err := config.Load(cfgDir)
	if err != nil {
		return fmt.Errorf("config.Load: %w", err)
	}
	if !created {
		return errors.New("config.Load 未生成默认配置")
	}
	cfg.Server.GameBind = "127.0.0.1:1"
	cfg.Features["probe"] = true
	if err := config.Save(cfg, cfgPath); err != nil {
		return fmt.Errorf("config.Save: %w", err)
	}
	cfg2, _, created2, err := config.Load(cfgDir)
	if err != nil {
		return fmt.Errorf("config.Load(2): %w", err)
	}
	if created2 || cfg2.Server.GameBind != "127.0.0.1:1" || !cfg2.Enabled("probe") {
		return errors.New("配置往返不一致")
	}
	p("[selfcheck] config  OK  %s", cfgPath)

	// 2) 存档：创建/查重/更新/落盘/重载
	dbPath := filepath.Join(dir, "db")
	db, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("store.Open: %w", err)
	}
	a1, err := db.Create("YG", "YG")
	if err != nil {
		return fmt.Errorf("store.Create: %w", err)
	}
	if _, err := db.Create("yg", ""); !errors.Is(err, store.ErrNameTaken) {
		return fmt.Errorf("用户名唯一性失效: %v", err)
	}
	if _, err := db.Update(a1.ID, func(a *store.Account) error {
		a.Nickname = "指挥官"
		a.Data["level"] = 1
		return nil
	}); err != nil {
		return fmt.Errorf("store.Update: %w", err)
	}
	if err := db.Save(); err != nil {
		return fmt.Errorf("store.Save: %w", err)
	}
	db2, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("store.Open(2): %w", err)
	}
	got, err := db2.ByUsername("yg")
	if err != nil {
		return fmt.Errorf("store.ByUsername: %w", err)
	}
	if got.Nickname != "指挥官" || got.Data["level"] != float64(1) {
		return fmt.Errorf("存档往返不一致: %+v", got)
	}
	if db2.Count() != 1 || db2.Dirty() {
		return fmt.Errorf("重载后状态异常: count=%d dirty=%v", db2.Count(), db2.Dirty())
	}
	p("[selfcheck] store   OK  %s", db2.Path())

	// 3) 帧编解码：往返 + 超长 + 空体
	var buf bytes.Buffer
	want := &gameproto.Frame{Opcode: 0x0100, Flags: 0x07, Body: []byte("hello-repubg")}
	if err := gameproto.WriteFrame(&buf, want); err != nil {
		return fmt.Errorf("WriteFrame: %w", err)
	}
	raw := append([]byte(nil), buf.Bytes()...)
	gotF, err := gameproto.ReadFrame(&buf, 1024)
	if err != nil {
		return fmt.Errorf("ReadFrame: %w", err)
	}
	if gotF.Opcode != want.Opcode || gotF.Flags != want.Flags || !bytes.Equal(gotF.Body, want.Body) {
		return errors.New("帧往返不一致")
	}
	var big bytes.Buffer
	big.Write([]byte{0xFF, 0x7F}) // len=32767 > 1024+3
	if _, err := gameproto.ReadFrame(&big, 1024); !errors.Is(err, gameproto.ErrFrameBig) {
		return fmt.Errorf("超长帧未被拒绝: %v", err)
	}
	p("[selfcheck] codec   OK  %s | %s", gotF, gameproto.HexDump(raw, 16))

	// 4) 会话注册表
	sm := session.NewManager()
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	sc := sm.Add(c1)
	sc.Set("stage", "login")
	if sm.Count() != 1 || sm.Peak() != 1 {
		return fmt.Errorf("会话计数异常: %d/%d", sm.Count(), sm.Peak())
	}
	if v, _ := sc.Get("stage"); v != "login" {
		return errors.New("会话状态读写异常")
	}
	if n := sm.CloseAll(); n != 1 || sm.Count() != 0 {
		return fmt.Errorf("会话清理异常: n=%d count=%d", n, sm.Count())
	}
	p("[selfcheck] session OK  total=%d", sm.Total())

	// 5) HTTP：healthz / 建号 / 查号 / GM save
	log := logx.NewDiscard(logx.Warn)
	h := httpapi.New(httpapi.Deps{
		DB:       db2,
		Cfg:      cfg2,
		Log:      log,
		Sessions: sm,
		Started:  time.Now(),
		Version:  version,
		CfgPath:  cfgPath,
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	code, body, err := httpDo("GET", srv.URL+"/healthz", "")
	if err != nil {
		return fmt.Errorf("healthz 请求: %w", err)
	}
	if code != 200 || !strings.Contains(body, "\"ok\": true") {
		return fmt.Errorf("healthz 异常: %d %s", code, body)
	}
	code, body, err = httpDo("POST", srv.URL+"/api/v1/accounts", `{"username":"tester","nickname":"测试员"}`)
	if err != nil {
		return fmt.Errorf("建号请求: %w", err)
	}
	if code != 201 || !strings.Contains(body, "测试员") {
		return fmt.Errorf("建号异常: %d %s", code, body)
	}
	code, body, err = httpDo("POST", srv.URL+"/api/v1/accounts", `{"username":"TESTER"}`)
	if err != nil {
		return fmt.Errorf("重复建号请求: %w", err)
	}
	if code != 409 {
		return fmt.Errorf("重复用户名应 409，实际 %d %s", code, body)
	}
	code, body, err = httpDo("GET", srv.URL+"/api/v1/status", "")
	if err != nil {
		return fmt.Errorf("status 请求: %w", err)
	}
	if code != 200 || !strings.Contains(body, "\"accounts\": 2") {
		return fmt.Errorf("status 异常: %d %s", code, body)
	}
	code, body, err = httpDo("POST", srv.URL+"/api/v1/gm/save", "")
	if err != nil {
		return fmt.Errorf("gm save 请求: %w", err)
	}
	if code != 200 {
		return fmt.Errorf("gm save 异常: %d %s", code, body)
	}
	p("[selfcheck] httpapi OK  %s", srv.URL)

	// 6) 大厅站：静态 index.html + 有样本接口 + 无样本空壳
	webRoot := filepath.Join(dir, "web")
	if err := os.MkdirAll(filepath.Join(webRoot, "front", "app"), 0o755); err != nil {
		return fmt.Errorf("建站点目录: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(webRoot, "api"), 0o755); err != nil {
		return fmt.Errorf("建接口目录: %w", err)
	}
	if err := os.WriteFile(filepath.Join(webRoot, "front", "index.html"), []byte("<html>repubg</html>"), 0o644); err != nil {
		return fmt.Errorf("写 index.html: %w", err)
	}
	if err := os.WriteFile(filepath.Join(webRoot, "api", "GetPassDataResult.json"), []byte(`{"Error":null,"Result":{"SeasonId":"eventpassdesc.202611"}}`), 0o644); err != nil {
		return fmt.Errorf("写接口样本: %w", err)
	}
	wan := webhost.New(webhost.Options{Root: webRoot, Version: version, Log: log})
	wsrv := httptest.NewServer(wan)
	defer wsrv.Close()

	code, body, err = httpDo("GET", wsrv.URL+"/index.html", "")
	if err != nil {
		return fmt.Errorf("静态站点请求: %w", err)
	}
	if code != 200 || !strings.Contains(body, "repubg") {
		return fmt.Errorf("静态站点异常: %d %s", code, body)
	}
	code, body, err = httpDo("POST", wsrv.URL+"/publicproxy/PublicProxyApi/GetPassDataResult", `[1,null]`)
	if err != nil {
		return fmt.Errorf("接口桩请求: %w", err)
	}
	if code != 200 || !strings.Contains(body, "eventpassdesc.202611") || !strings.Contains(body, "CorrelationId") {
		return fmt.Errorf("接口桩异常: %d %s", code, body)
	}
	code, body, err = httpDo("POST", wsrv.URL+"/publicproxy/PublicProxyApi/NotCaptured", `[1,null]`)
	if err != nil {
		return fmt.Errorf("空壳接口请求: %w", err)
	}
	if code != 200 || !strings.Contains(body, `"Result":null`) {
		return fmt.Errorf("空壳接口异常: %d %s", code, body)
	}
	p("[selfcheck] webhost OK  %s", wsrv.URL)

	// 7) 动态数据层：背包 / 装备 / 卡池 / 匹配 / 人机 / 脱机 / 大厅（WS 帧级，端到端）
	if err := selfCheckGame(dir, webRoot, version, log, out); err != nil {
		return fmt.Errorf("动态数据层自检: %w", err)
	}

	p("[selfcheck] 全部通过")
	return nil
}

func httpDo(method, url, body string) (int, string, error) {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, "", err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", err
	}
	return resp.StatusCode, string(raw), nil
}
