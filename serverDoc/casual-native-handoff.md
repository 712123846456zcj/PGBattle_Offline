# 2611 休闲匹配：大厅与原生运行端的交接

## 大厅侧

`ChangePartyMatchingTicket` 保存当前选择；`RequestReady(true)` 或 `RequestMatch` 启动排队；`RequestReady(false)` / `CancelMatch` 取消。`Invalidate("client.match")` 通知客户端重读 `GetUserMatchingInfo`。每次排队持有独立票据快照和 attempt，重复开始不会再次申请房间。

休闲匹配仅支持 `airoyale/squad` 和 `airoyale/squad-fpp`，缺省地图为 `erangel_airoyale`。当前只有一个客户端席位，直接生成完整名单并排队分配，不等待不存在的真人。现行配置是 1 真人、3 本队 AI、16 敌方 AI；配置总人口最多 100，容量验证不是多人并发验证。

## 运行端接入点

`webhost.Options.CasualRuntime` 是注入点。实现 `AllocateCasual(ctx, plan)` 时，使用 `plan` 的地图、队列和完整名单；目的地图实际可加载、对局端可接收入场会话后才返回 `CasualAdmission`。回执携带对应匹配 ID、地图和队列、运行端签发的入场参数、到期时间及幂等释放回调。取消或超时后不要创建新房间；已在途的迟到回执由大厅释放，不能推进新队列。已交付的回执由运行端处理未领取过期，不依赖分配 context 保活。

只有回执有效并成功写出 `StartGameConfirmed`，大厅才进入 `Gaming` 并记交付。这个状态表示**已发进场通知**，不是成功进图的证明。最后一个大厅连接断开会清理待匹配或已交付的大厅状态。没有运行端时仍可取消，30 秒后复位；不会使用 `push_start_game`、静态 `game_server_addr` 或 POBG 兜底。

## 本机控制面（默认关闭）

`repubg` 支持通过 `ServerConfig/server.json` 的 `match.casual_runtime_url` 连接本机分房进程；字段缺省或留空时不启用。示例（只合并到已有 `match`，不要覆盖其他字段）：

```json
{"match":{"casual_runtime_url":"http://127.0.0.1:28162"}}
```

不要给 `matchd` 配置这个地址。这里只接受带端口的数字环回 HTTP 地址（IPv4 或 IPv6），不走系统代理、不跟随重定向；开局回执中的游戏端地址也必须是本机。控制面与原客户端收取的对局地址是两个不同用途的接口。供同一台机器上的受信任进程使用，不对公网开放。

| 操作 | 请求与约束 |
| --- | --- |
| `PUT /v1/rooms/{matchId}` | JSON `{"protocol":"2611.1.2.11","plan":{...}}`。`plan` 是 `webhost.MatchRecord`，含完整 AI 名单（队伍/槽位/难度/技能）。唯一真人为队伍 0、槽位 0。请求路径 ID 与 `plan.matchId` 一致；同 ID 不得分配两个房间。 |
| 成功回执 | HTTP 200 或 201；返回 `protocol`、`state: "ready"`、`matchId`、`mapName`、`partyType`、`address`（原生端 `ip:port`）、`sessionId`、`token`、`udp`（`Key`、`ServerIV`、`ClientIV`）及 RFC 3339 `expiresAt`。必须在实际房间可接入后才回执，不能用正在加载的房间冒充。 |
| `DELETE /v1/rooms/{matchId}` | 幂等释放尚未交付的预约，可以发生在 PUT 还未结束时；运行端必须让释放赢过未完成的分配。大厅在取消、超时、回执不合格或无法交付时按原匹配 ID 尝试释放，不使用回执里的 ID；丢包时仍依靠运行端回收未领取的会话。 |

## 自研分房进程 `roomd`

`roomd` 实现上述控制端，仅绑定 `127.0.0.1`，默认端口 28162。它校验地图、队列和编队槽位，再为每局启动一个由维护者指定的前台 worker。没有 worker 不启动；`roomd` 不生成游戏凭据，不监听游戏端口，也不加载地图。启动命令仅在实际 worker 实现后使用：

```powershell
.\serverDone\repubg-roomd.exe -port 28162 -worker 'E:\path\to\native-worker.exe'
```

worker 的 stdin 收到一行与 PUT 请求相同的 JSON，随后收到 EOF。stdout 只写逐行 JSON：地图加载、会话可接受后写 `{"event":"ready","room":{...}}`，其中 `room` 为上述成功回执；原客户端实际入场时写 `{"event":"claimed"}`。保持进程运行直到对局结束；不要在 stdout 写普通日志，不要派生独立子进程。测试夹具不是可部署的 worker。

同 ID、同名单的重试复用尚未领取的房间；取消保留 60 秒 ID 墓碑，挡住延迟 PUT 或旧回执。worker 启动限时 25 秒，入场凭据最长有效 60 秒；未入场过期自动结束 worker。已入场的房间由 worker 决定结束时机，预约 DELETE 不终止正在进行的对局。控制服务关闭会终止它管理的 worker。最多同时管理 4 个 worker，HTTP 输入与输出均有限额。回执只表示 worker 声明就绪，不代替原版客户端实机验证。

## 未接通：原生艾伦格

本仓库还没有可加载艾伦格、接收 2611 原客户端并同步玩家和 AI 的对局进程。`matchd` 是独立 HTTP 俯视测试场；`gameproto` / `netsim` 是实验传输脚手架。它们都不是原客户端可以加入的 2611 对局服务器。配置到 WS 的集成用例用模拟分房服务验证，既未启动游戏也未验证实机进图。下一次实机验收需要已能加载地图的兼容运行端，再由维护者手动选择休闲匹配，核对地图和实际生成的玩家与 AI。
