# 统一 AgentMate 节点

每台电脑都运行 `agentmate daemon`：采集本地 hooks、订阅多个远程来源、发布本机数据、管理本机 USB 设备。没有代理运行模式。面板默认为 `http://127.0.0.1:8765/`；远程 HTTPS 默认监听 `0.0.0.0:8766`，使用令牌和精确证书指纹校验。

## 来源与连接方向

在设备所在电脑的面板中添加远程来源，填写对方 HTTPS 地址、接入令牌和证书指纹。接入信息从对方本机面板显式导出，也可在对方服务器上用命令行查询；远端面板可以通过 SSH 转发访问。来源可分别启停，多项同时启用。

本地来源固定为 LOCAL。远程名称为 3–8 个字母、数字或下划线，自动转大写，本机必须唯一，不能使用 LOCAL。服务节点分配 S1、S2 等短名，两个 provider 共用该来源的编号序列。设备显示 LOCAL*S1、WSL*S1 等标题，provider 使用图标辨认。短名在来源进程内保持稳定，不持久化会话。

本机只向订阅客户端发布本机采集的数据，不重新发布已订阅的其他来源。因此互相订阅不产生环路。源节点重启时用新的启动代次隔离旧数据；重复订阅同一节点或订阅自身会被拒绝。

- 停用：断开连接并移除会话、配额及设备投影，保留配置。
- 删除：同时删除来源配置。
- 离线：保留最后会话并标记离线，冻结计时，清除过期配额，不影响其他来源。
- 恢复：同步当前快照，不从快照推断或补发历史提醒。

已结束会话可在会话卡片中删除，或按当前来源筛选批量清理。仅 `ended` 可删除，任务结果、等待、超时和离线状态都保留。本地删除通过会话管理器执行，并保留拒绝迟到事件及识别恢复所需的最小进程与 turn 守卫；远程历史仅从当前节点的汇总快照、面板和设备投影移除，不向来源节点发送写操作。远程重复快照不会恢复同一份已清理历史，会话恢复或来源启动代次变化后正常显示。所有清理信息仅在内存中。

账号配额按来源区分，不相加，也不假定多台机器属于同一账号。设备容量有限，按状态优先级选择会话；配额按来源和 metric 稳定排序截取现有容量。

订阅客户端页列出连接到本机的节点及最近通信时间。设备设置仅在设备所在节点的面板操作，开启面板外部访问并登录后，可在局域网控制该节点的设备；节点订阅协议仍不提供设备命令。

## 安装与本地 hooks

macOS/Linux：

```sh
./install.sh
./install.sh --skip-hooks
./install.sh --providers codex --replace-hooks
./install.sh --binary /absolute/path/agentmate --skip-hooks
```

Windows：

```powershell
.\install.cmd
.\install.cmd -SkipHooks
.\install.cmd -Providers codex,claude -ReplaceHooks
```

Windows 的 `install.cmd` 使用仅作用于安装进程的 `-ExecutionPolicy Bypass` 调用 `install.ps1`，无需手动设置执行策略，也不改变用户或系统策略。各平台安装入口调用同一 Go 安装器。默认安装 PATH 中检测到的 Codex/Claude hooks；`--skip-hooks` 不修改 agent 配置，服务仍提供 hook 接口。已有配置合并并备份，只有显式 replace 才替换 hooks。

Unix hooks 使用 `~/.agentmate/run/agentmate.sock`。Windows hooks 使用独立回环 HTTP 接口，默认 `127.0.0.1:8768`；面板地址与 hook 地址独立。Windows hook 客户端读取默认配置的 hook_listen；使用自定义配置或命令行临时覆盖 hook 地址时，需要显式设置 AGENTMATE_ENDPOINT。hook 不写 stdout，投递失败写 stderr 且非致命。Claude status-line 保留已有命令的输出。

Windows 命令使用 UTF-16 编码 PowerShell 包装器转发 UTF-8 stdin，Codex 使用 commandWindows 覆盖。依据：[Codex hooks](https://learn.chatgpt.com/docs/hooks)、[Claude hooks](https://code.claude.com/docs/en/hooks)。Windows 实际 shell、hooks 和串口行为仍需实机验证。

用户级自启动：macOS LaunchAgent、Linux 用户 systemd、Windows 登录计划任务。WSL 或容器中没有可用 systemd 时，可以手动运行 `~/.agentmate/bin/agentmate daemon`；服务管理器恢复后执行 configure-service。安装不启用 linger、不安装系统级服务。

## 配置与升级

`~/.agentmate/config.json` 保存配置版本、节点身份、来源及启用状态、监听和设备选项。`server.json` 保留身份、令牌、证书和私钥。配置采用备份、同步、原子替换；Unix 目录 0700 / 配置 0600，Windows ACL 限定当前用户和 SYSTEM。会话、连接状态、设备快照仅在内存中。

旧 proxy.json 自动迁移：原选中来源启用，其余停用；不合规或重复名称生成 NODE001 等唯一短名。原配置保留；原 server.json 身份及凭据保留。安装会停用并备份旧代理自启动项，随后启动统一服务。

远程协议及设备 AT 协议均为 2，必须配套升级服务、来源节点和固件。旧 proxy 命令、模式参数、单选来源接口、远程设备操作接口已移除。

## API

面板数据接口要求密码登录，写操作另外要求同源 Origin。首次设密仅允许回环连接和本机 Host；外部访问默认关闭，可在页面保存并重启后开启。普通配置读取不返回令牌，修改时令牌留空保留已有值。节点凭据导出与服务升级继续限制本机连接。Hook 使用独立的私有传输，无需面板登录；显式使用面板 HTTP hook 地址时，仅接受回环的非浏览器客户端。

| 本机接口 | 用途 |
| --- | --- |
| GET /v1/auth | 密码设置及当前登录状态，不返回密码哈希 |
| POST /v1/auth/setup | 首次在本机设置密码，JSON 为 password |
| POST /v1/auth/login、POST /v1/auth/logout | 密码登录与退出；登录返回 cookie，退出接收空 JSON 对象 |
| POST /v1/auth/password | 修改密码，需要 current_password 与 password，注销其他登录 |
| GET /v1/web-access、PATCH /v1/web-access | 当前与保存的监听地址；PATCH 接收 external_access 布尔值，保存后需重启 |
| POST /v1/restart | 接收空 JSON 对象，响应 202 并刷新响应后重新初始化 daemon；升级进行中返回 409 |
| GET /v1/runtime | 节点、来源、本地采集及订阅客户端状态 |
| GET /v1/sources | 脱敏配置及来源状态 |
| POST /v1/sources | 创建来源；ID 自动分配 |
| PATCH /v1/sources/{id} | 修改名称、地址、enabled、令牌或指纹 |
| DELETE /v1/sources/{id} | 删除来源 |
| GET /v1/clients | 订阅客户端列表 |
| GET /v1/access/export、POST /v1/access/export | 显式导出接入信息，不返回私钥；GET 支持本机无 Origin 的命令行请求 |
| GET /v1/status、GET /v1/sessions | 汇总会话，含 source_id、source_epoch、host_label、session_short_name |
| DELETE /v1/sessions | 删除一个已结束会话；JSON 为 source_id、source_epoch（本机留空）、provider、session_id；状态已变化返回 409 |
| POST /v1/sessions/clear-ended | 批量清理已结束历史；空 JSON 对象清理全部来源，或指定 source_id 和 source_epoch；返回 deleted 数量 |
| GET /v1/codex-usage | 来源分离的配额及带命名空间的平面列表 |
| GET /v1/devices | 本机设备 |

无显示屏服务器可通过 SSH 转发打开本机面板完成首次设密。命令行先使用同源 `Origin` 调用 `POST /v1/auth/login`，将返回的 cookie 保存到私有 cookie 文件（`curl -c`），再携带 cookie 查询（面板端口自定义时替换端口）：

```sh
curl -fsS -b /path/to/private-cookie-file http://127.0.0.1:8765/v1/access/export
```

GET 导出要求回环连接及本机 Host；携带 Origin 时仍须同源，浏览器跨站或跨源请求会被拒绝。响应禁止缓存。返回的是服务节点已有的接入令牌和证书指纹，与查询客户端无关；重复查询不会生成或轮换凭证。

远程监听只提供 `/v2/subscriptions/register`、`stream`、`report`、`unregister`；注册使用节点令牌，后续请求使用连接租约。SSE 带启动代次与序号，快照修复回放缺口，提醒去重并受时效限制；无设备命令通道。
