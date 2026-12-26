# PGBattle_Offline

PUBG 本地服务端模拟器 —— 面向协议研究与游戏交互逻辑学习的社区免费开源项目。

## 项目性质与免责声明

- 本项目是**非官方、非商用的社区免费开源项目**，与 Krafton、PUBG Corporation、腾讯、Steam 等任何公司均无关联，也未获得其授权、认可或支持。
- 本项目**完全免费**，不提供任何付费版本、会员、内购、赞助解锁或商业授权，项目成员不通过本项目获取任何收益。
- 本项目仅用于编程语言进阶研究、网络协议分析与数据传输逻辑的学习交流，**不包含游戏本体**，也不构成对任何游戏服务的替代。
- 游戏本体及相关商标、素材的所有权利归其各自权利人所有。本仓库仅包含服务端模拟程序源码。
- 本项目按"现状"提供，不附带任何明示或暗示的担保；使用本项目所产生的一切后果由使用者自行承担。
- 如权利人认为本项目内容侵犯其权益，请通过 Issue 联系，我们会在核实后尽快处理。
- 禁止将本项目用于任何商业用途、付费分发、二次售卖或任何违法用途。转载请注明本项目出处。

## 玩家：如何游玩

1. 打开本仓库的 [Releases](https://github.com/712123846456zcj/PGBattle_Offline/releases) 页面，下载最新的发行版压缩包（不要直接从仓库源码运行）。
2. 将压缩包**完整解压**到路径中不含中文和空格的目录，例如 `D:\PGBattle_Offline`。
3. 确认本机已通过 Steam 安装好 PUBG。
4. 双击目录中的 `Start-RePUBG.bat`，等待命令行窗口提示服务端就绪，游戏会自动启动并进入大厅。
5. 游玩结束后，双击 `Stop-RePUBG.bat` 关闭服务端与相关进程。
6. 存档位于 `serverDone\db`，删除该目录即可重置存档。

小提示：

- 启动前请关闭其它网络代理或加速器，避免与本地链路冲突。
- 若提示端口被占用，请先运行一次 `Stop-RePUBG.bat` 再重新启动。
- 运行异常时请查看 `serverDone\logs\repubg-local.log`，反馈问题时附上该日志片段。

## 开发者：构建与部署

### 环境要求

- Windows 10/11 x64
- Go **1.27** 或更高版本（见 `_server/go.mod`；服务端只使用标准库，无第三方依赖）

### 构建

```powershell
cd _server
go vet ./...
go build -trimpath -ldflags "-s -w" -o ..\repubg-local.exe ./cmd/repubg
```

也可以直接运行：

```powershell
cd _server
go run ./cmd/repubg
```

### 自检与命令行参数

```powershell
.\repubg-local.exe -selfcheck     # 跑内置自检后退出（不启动监听）
.\repubg-local.exe -version       # 打印版本信息
.\repubg-local.exe -config ServerConfig
.\repubg-local.exe -game-bind 0.0.0.0:27015 -api-bind 127.0.0.1:27016
```

| 参数 | 说明 |
| --- | --- |
| `-config <dir>` | 配置目录，相对主程序目录或绝对路径，默认 `ServerConfig` |
| `-game-bind <addr>` | 覆盖配置中的客户端协议监听地址 |
| `-api-bind <addr>` | 覆盖配置中的 GM / 运维 HTTP 监听地址 |
| `-selfcheck` | 执行自检后退出 |
| `-version` | 打印版本后退出 |

### 运行目录

`repubg-local.exe` 以**自身所在目录**为根目录。所有相对路径都相对这里解析：

| 路径 | 说明 | 是否必须 |
| --- | --- | --- |
| `ServerConfig/server.json` | 外部高级配置；文件不存在时自动生成默认配置 | 否 |
| `web/` | 大厅前端静态站：`front/`、`images/`、`api/`、`local/` 覆盖层 | 完整大厅功能需要 |
| `web/api/GetCategorizedCrateSummaryDataGzipped.gz.b64` | 开箱卡池概率表（gzip + base64 的 JSON） | 开箱 / 抽卡需要 |
| `gamedata/` | ID 索引目录，仅 GM 后台检索使用 | 否 |
| `logs/` | 运行日志 `repubg-local.log`（按 `log.max_mb` 轮转） | 自动创建 |
| `db/` | 账号与玩家存档（JSON，含 `db/players/`） | 自动创建 |

> 仓库中只包含服务端源码。`web/` 静态资源、`gamedata/` 等运行数据请从 Releases 的发行包获取，或自行准备。

### 默认端口

| 端口 | 用途 |
| --- | --- |
| `27015` | 客户端协议（game，`server.game_bind`） |
| `27016` | GM 与运维 HTTP（`server.api_bind`，浏览器打开 `http://127.0.0.1:27016/`） |
| `28080` | 大厅站点 HTTP（`web.bind`，默认值；实际部署可改到其它端口） |

### 配置要点（`ServerConfig/server.json`）

- `storage.dir` / `log.dir` / `web.dir` / `gamedata.dir`：相对主程序目录的路径，也可写绝对路径。
- `features`：`web`（大厅静态站与协议处理）、`api`、`gm_api`、`autosave`、`hex_trace`、`game_sock` 等功能开关。
- `bots` / `match`：人机补位与脱机对局（`launch_offline`、`delay_ms` 等）。
- `web.dir` 下的 `local/` 目录优先级最高，可用来覆盖前端资源、翻译与图标。

### 源码结构

```
_server/
  cmd/repubg/         主程序入口、启动装配、自检（selfcheck*.go）
  cmd/netsim/         网络收发模拟小工具
  internal/config/    外部配置加载/保存与默认值
  internal/gamedata/  ID 索引（GM 检索用）
  internal/gameproto/ 客户端二进制协议编解码
  internal/httpapi/   GM / 运维 HTTP 接口与内置 GM 页面
  internal/crate/     卡池概率表加载与抽奖
  internal/player/    玩家档案、背包、货币、外观装备
  internal/session/   客户端连接会话管理
  internal/store/     账号与服务端存档（JSON）
  internal/logx/      日志
  internal/webhost/   大厅站与游戏协议处理：game.go、web.go、match.go、
                      party.go、results.go、modes.go、skin.go、store.go 等
```

## 参与贡献

- 欢迎提交 Issue 反馈问题（附日志片段与复现步骤）或 Pull Request。
- 提交前请先跑 `go vet ./...` 与 `repubg-local.exe -selfcheck`。
- 请保持代码可在 Windows + Go 1.27 标准库环境下直接编译，不引入第三方依赖。
