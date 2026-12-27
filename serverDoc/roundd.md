# 自研对局开发进程 `roundd`

`roundd` 单进程承载一局服务端模拟，复用已有 AI、受击、倒地和队友救援逻辑。它只绑定本机，使用独立的 `repubg-round-dev/1` HTTP 协议。实际场景为 `local-test-arena`；大厅票据上的 `erangel_airoyale` 不表示已加载艾伦格。不能把 `roundd` 配到 `roomd -worker`、`casual_runtime_url` 或 `game_server_addr`。

## 本地运行

```powershell
.\serverDone\repubg-roundd.exe -population 20
```

支持 `-population 100`、`-plan <MatchRecord JSON 路径>`（`-` 表示 stdin）、`-bot-accuracy` 和 `-bot-aggression`。stdout 返回一行 `dev-ready` JSON，包含 `url`、`matchId`、`token` 和 `expiresAt`。凭据仅用于本机开发，不要贴到共享日志。未入场约一分钟自动退出；结算保留 15 秒。

开发客户端使用 `Authorization: Bearer <token>`：

- `POST /v1/enter`：确认入场并返回初始状态；重试不会重置房间。首次入场前 AI 和对局时钟不推进。
- `GET /v1/state`：读回当前快照，含局内演员、生命、倒地、枪线、已接受的输入序号和结算状态。
- `POST /v1/input`：发送 JSON `{"matchId":"<matchId>","seq":1,"move":{"x":1,"z":0},"aim":{"x":50,"z":50},"act":false}`。服务端拒绝不同房间 ID、过期序号及非法坐标，20 Hz 推进对局。

`go test ./cmd/roundd ./internal/matchruntime` 覆盖真实环回 HTTP：非法凭据、入场前无推进、1 真人加 19/99 AI、玩家输入确认、AI 行为、重复入场及未领取过期。100 人是单客户端容量用例，不是 100 路并发。

2611 原版地图加载与客户端状态同步尚未实现。此进程是自研服务器模拟核心的独立运行形态，不是 3D 艾伦格的实机验收结果。
