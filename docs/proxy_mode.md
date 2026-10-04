# 代理模式

## 两种运行模式

`agentmate daemon` 接收本机 hooks、维护内存中的会话状态、采集 Codex 用量；默认同时管理直连 USB 设备并接受代理注册。`agentmate proxy` 管理设备所在电脑的 USB 串口，主动连接服务端，不运行 hooks、进程发现或本地用量采集。

| 监听器 | 默认地址 | 用途 |
| --- | --- | --- |
| daemon HTTP | `127.0.0.1:8765` | 本机面板与现有 API |
| daemon HTTPS | `0.0.0.0:8766` | 经过鉴权的代理专用协议 |
| proxy HTTP | `127.0.0.1:8767` | 本机设备、服务端配置与会话面板 |

Hook 仍投递到服务端本机的 `~/.agentmate/run/agentmate.sock`。修改 HTTP 或代理监听地址不会改变这个 socket。代理专用监听器不提供 hook 写入接口、配置导出或 Web 页面。

这里的“代理发现”是代理主动注册，不是局域网广播。服务端面板可以查看已注册代理及其设备；只有选中该服务端的代理允许远程设备配置。

## Windows 设备 + WSL 服务端

在 WSL 中继续运行并安装 daemon：

```sh
./agentmate daemon
# 默认开启直连设备发现与代理接入，也可以分别关闭：
./agentmate daemon -devices-enabled=false
./agentmate daemon -proxy-enabled=false
```

Windows 上构建代理：

```powershell
go build -buildvcs=false -o agentmate.exe ./cmd/agentmate
.\agentmate.exe proxy
```

设备接在 Windows USB 上，代理自动发现 CH340 的 COM 口，无需将 USB 绑定到 WSL。必要时显式指定：

```powershell
.\agentmate.exe proxy -device-ports COM3
```

1. 从 Windows 浏览器打开 WSL 服务端面板 `http://127.0.0.1:8765/`，点击“查看代理接入信息”，复制访问令牌和证书 SHA-256 指纹。
2. 打开代理面板 `http://127.0.0.1:8767/`，添加服务端，地址填 `https://127.0.0.1:8766`，填入令牌和指纹。
3. 保存后自动连接。只有一个服务端时直接选中；USB 设备接入后显示该服务端的会话与用量。

如果 WSL 的网络或转发设置不能通过 localhost 访问，使用 Windows 可达的 WSL 地址，并确保代理 HTTPS 监听端口可达。

## 本机设备 + 局域网服务器

服务器运行 daemon，本机运行 proxy。代理面板中的地址填写 `https://服务器地址:8766`。访问令牌和指纹从服务端本地面板取得；若服务器没有浏览器，可通过 SSH 转发该面板：

```sh
ssh -N -L 18765:127.0.0.1:8765 user@server
```

打开 `http://127.0.0.1:18765/` 查看接入信息。也可将代理专用端口一起转发，此时代理连接转发后的 HTTPS 地址：

```sh
ssh -N -L 18766:127.0.0.1:8766 user@server
# 代理面板使用 https://127.0.0.1:18766
```

不需要让服务端反向访问本机代理。若代理接入只经过 SSH 转发，可让 daemon 使用 `-proxy-listen 127.0.0.1:8766`。

## 多服务端与离线行为

代理可以保存多个服务端，并与所有已配置完整的服务端保持注册和 SSE 连接。全部本地设备一次只显示一个来源，不合并会话。

- 一个服务端自动选中。首次配置多个且没有选择时，在页面选择一个来源。
- 选择保存到配置文件，重启恢复。切换后立即替换会话与用量，清除旧来源提醒，并拒绝旧选择代次的待执行设备指令。
- 未选中的服务端仍可看到代理及设备，无法配置设备，也不能改变代理选择。
- 所选服务端断线后保持选择，不自动切换。Web 保留最后快照并标记离线；未结束会话在设备上显示 `offline`，任务计时冻结，用量清空。
- USB 连接、设备心跳、校时和本地亮度／旋转／信息页操作仍可使用。恢复后完整同步；不从任务完成态推断新的提醒。
- 设备时间采用代理所在地时区；任务计时从服务端累计时间恢复，不对远程 PID 执行本地检查。

## 配置与安全

首次启动生成 `~/.agentmate/server.json`，保存服务端身份、随机访问令牌、自签名证书及私钥。代理配置默认在 `~/.agentmate/proxy.json`，保存稳定代理身份、名称、服务端列表、凭据和选择。`proxy -config /absolute/path/proxy.json` 可指定其他配置文件。

代理必须使用 HTTPS，并校验精确的 SHA-256 证书指纹及有效期。不提供跳过验证选项；证书更换后要更新代理配置。可先只保存地址，再通过 Web 补齐令牌和指纹；普通配置读取不返回令牌，编辑时令牌留空保留旧值。

配置保存采用同目录临时文件替换，旧配置先备份为 `*.agentmate-TIMESTAMP.bak`。Unix 配置目录权限为 `0700`，文件和备份为 `0600`；Windows ACL 限定为当前用户与 SYSTEM。不要将配置或接入信息提交到仓库。

仅配置和凭据持久化。会话、代理注册表、设备快照、消息回放与操作结果只存在于进程内存中。

## 用户登录自启动

macOS／Linux 安装代理时跳过 hooks：

```sh
./install.sh --mode proxy
# 已有绝对路径的二进制时，也可单独配置：
~/.agentmate/bin/agentmate configure-service --mode proxy
```

- macOS：`~/Library/LaunchAgents/com.agentmate.proxy.plist`，日志在 `~/.agentmate/logs/proxy.log` 与 `proxy.err.log`。
- Linux：用户级 `agentmate-proxy.service`，用 `systemctl --user status agentmate-proxy.service` 或 `journalctl --user -u agentmate-proxy.service -f` 查看。

Windows：

```powershell
.\install.ps1
# 默认取脚本旁的 agentmate.exe，也可以指定二进制：
.\install.ps1 -Binary C:\path\agentmate.exe
# 已安装时单独配置：
& "$env:USERPROFILE\.agentmate\bin\agentmate.exe" configure-service --mode proxy
```

Windows 使用当前用户登录触发的计划任务 `AgentMate Proxy-<用户 SID>`，无需保存登录密码。后台代理日志为 `~/.agentmate/logs/proxy.log`，失败后由计划任务重启。重新安装会备份已有程序／任务配置，停止旧任务并立即启动新任务。

daemon 和 proxy 使用独立的自启动项。若同机同时运行两者，需要配置 daemon 禁用本地设备或为两者指定不重叠的串口，避免竞争同一设备。自启动属于用户登录级，不安装系统级服务。

## 网络与本机 API

代理协议单独版本化，目前为协议 1。注册使用服务端访问令牌；之后使用限定到该代理当前连接的短期凭据。重新注册使旧凭据失效，重复在线实例返回冲突。

| 代理专用接口 | 行为 |
| --- | --- |
| `POST /v1/proxy/register` | 注册代理并取得连接凭据与服务端启动标识 |
| `GET /v1/proxy/stream` | SSE：完整快照、提醒、设备指令 |
| `POST /v1/proxy/report` | 上报选择代次、活动状态和本地设备 |
| `POST /v1/proxy/results` | 回报设备实际执行结果 |
| `POST /v1/proxy/unregister` | 正常退出时尽力注销 |

SSE 带启动标识与递增序号，客户端去重并检查序号缺口。服务端保存最多 60 秒、1,024 条消息；重连窗口内可回放，窗口外发送当前快照。设备指令不回放。提醒有效期为 15 秒，首次连接、来源切换或代理重启不补发历史提醒。服务端定期发布完整快照以更新用量和计时，SSE 心跳与代理报告每 10 秒一次；30 秒无有效通信视为离线，重连采用指数退避及抖动。

状态订阅与网络队列有界，慢订阅者断开后重新同步，不阻塞 hooks 或其他代理。

| 本机 Web API | 行为 |
| --- | --- |
| `GET /v1/runtime` | 当前模式、连接状态；daemon 返回注册代理 |
| `GET/PUT /v1/proxy-config` | 读取脱敏配置／保存代理配置，仅 proxy 提供 |
| `POST /v1/proxy-selection` | `{"id":"服务端配置 ID"}`，仅 proxy 提供 |
| `POST /v1/proxy-access/export` | 显式导出令牌与指纹，仅 daemon 提供 |
| `GET /v1/devices` | 原有设备字段及连接类型、代理身份、可配置性和操作路由 |
| `PATCH /v1/proxies/{proxy_id}/devices/{device_id}/settings` | 每次一项亮度或旋转设置，返回 `202` 和操作 ID |
| `POST /v1/proxies/{proxy_id}/devices/{device_id}/show-info` | 临时信息页，返回 `202` 和操作 ID |
| `GET /v1/device-operations/{id}` | 查询远程操作：`queued`、`applying`、`succeeded` 或 `failed` |

远程操作有效期为 10 秒，查询可区分执行失败、超时、来源切换与断线。服务端和代理分别校验当前选择与代次，代理在串口写入前再次校验。设备本地与远程操作共用串口队列。

配置、选择、接入信息导出和设备写入只接受本机回环连接且 `Origin` 与 `Host` 同源。浏览器不直接访问服务端，所有远程凭据和通信由本机代理管理。

## 验证范围

自动化测试覆盖广播订阅、注册鉴权、凭据隔离、TLS 指纹、双服务端切换、设备操作回执、离线计时、提醒去重、SSE 序号恢复、队列溢出、Web 写入限制、私有配置与自启动配置生成。

Windows／macOS／Linux 交叉编译不能替代实机验收。发布前还需验证 Windows USB + WSL、局域网服务器、设备热插拔、真实串口远程设置，以及三平台用户登录自启动。
