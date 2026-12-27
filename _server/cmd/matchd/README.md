# 本地对局运行端（matchd）

这是独立运行的服务端对局原型，不是 2611 对局协议实现。它复用大厅的休闲编队规则，但只为自带的俯视测试客户端提供服务；不会发 `StartGameConfirmed`，不改 live 大厅、系统代理或客户端，不读写玩家存档。

## 手动验收

在项目根目录的 PowerShell 中运行：

```powershell
.\serverDone\repubg-matchd.exe
```

手动打开 `http://127.0.0.1:28161/`。若端口被占用，可用 `-port 28162` 并打开进程打印的地址。仅绑定本机，不需要 Steam。`Ctrl+C` 退出。

1. **1 人 + 1 AI**：绿色玩家可由 WASD 或方向键移动；等红色 AI 靠近，用鼠标瞄准并按住左键进行标记。观察 AI 移动、生命变化、结算。
2. **匹配休闲 20 人**：立即拿到艾伦格票据的待进入房间；30 秒内可以取消或进入。取消后重新匹配，再点「进入测试场」，应出现 1 名玩家、3 名蓝色队友和 16 名红色对手。
3. **容量 100 人**：验证初始总人数为 100，输入仍有效。这是单客户端、99 个服务器 AI 的容量冒烟测试，不代表 100 路客户端并发能力。

## 重新构建

在 PowerShell 中从项目根目录执行：

```powershell
$root = (Get-Location).Path
$env:GOROOT = Join-Path $root '_portable-tools/go'
$env:GOPATH = Join-Path $root '_portable-tools/gopath'
$env:GOCACHE = Join-Path $root '_portable-tools/gocache'
$env:GOMODCACHE = Join-Path $env:GOPATH 'pkg/mod'
$env:GOTOOLCHAIN = 'local'
Push-Location _server
try {
    & "$env:GOROOT/bin/go.exe" test ./...
    if ($LASTEXITCODE -ne 0) { throw 'Go tests failed' }
    & "$env:GOROOT/bin/go.exe" build -trimpath -o ../serverDone/repubg-matchd.exe ./cmd/matchd
    if ($LASTEXITCODE -ne 0) { throw 'matchd build failed' }
} finally { Pop-Location }
```

## 接口边界

`POST /api/rooms` 创建或替换一个房间（`scenario`: `duel` / `casual` / `capacity`）；`POST /api/input` 提交带 `room` 和递增 `seq` 的输入；`GET /api/state` 获取当前全量快照。运行端以 20 Hz 模拟角色、AI、伤害和结算。老房间的输入不能写入新房间，未续期的输入在 10 个步进后停止生效。

原客户端接入需要单独实现、验证原生适配。该 HTTP 接口不应填进 `game_server_addr`，也不能用本测试场的结果替代 2611 进入 3D 地图的实机验收。

## 休闲票据交接

网页提交与大厅同形的票据到 `POST /api/match`；支持 `airoyale/squad` 和 `airoyale/squad-fpp`，缺省地图为 `erangel_airoyale`。返回待进入的房间；`GET /api/match` 可读回，`POST /api/match/enter` 确认进入，`POST /api/match/cancel` 释放房间。两个 POST 都需要 `room`。确认前不会运行待进入的房间；超时或取消的房间不能进入。`mapKey` 是票据地图，实际 `arena` 是 `local-test-arena`。仅测试页使用这套接口，不接管 2611 大厅 RPC。

## 小队 AI（测试场）

休闲 20 人和 100 人档启用倒地、流血淘汰、全队淘汰、AI 救援。同队 AI 在安全区内靠近倒地队员后连续救援 3 秒，成功恢复 35 生命；敌方 AI 不对倒地目标开火。倒地用橙圈和救援进度标识，未命中枪线用灰色显示。

可用 `-bot-accuracy 65 -bot-aggression 65`（各为 0–100）独立调整命中率与开火距离/间隔，单挑场景保留原基线。设置只影响本测试场，无 GM 侧栏或原生地图接入。
