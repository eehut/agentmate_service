# AgentMate

AgentMate 是一个本地 Go 守护进程，收集 Codex、Claude Code 与 Antigravity (`agy`) 的生命周期 hook，并汇总 agent 会话状态。同一个服务可订阅 WSL 或远程节点，并将本地与多个远程来源的会话汇总到本机通过 USB 或蓝牙连接的设备。

Provider 行为集中在 `internal/adapter`：`CodexAdapter`、`ClaudeAdapter` 与 `AgyAdapter` 实现同一套 `Adapter` 接口，负责 hook 映射、hook 配置、CLI 检测与进程边界（以及可选的载荷归一化、hook 响应与配置合并）。Hook 运行器、安装器与进程发现均通过 adapter 注册表工作；daemon 接收规范化后的 `AgentEvent`。要新增 provider，实现该接口并在该包的 registry 中注册到 `adapter.All()` / `adapter.Get()`。Provider 特有的 payload 字段可从 `Payload.Raw` 读取。

## 构建

三平台预编译发布包与对应安装说明见 [release](release/README.md)。运行 `./release/build.sh` 可生成 macOS、Linux、Windows 的 amd64／arm64 发布包，三平台使用同一服务。

```bash
go build -buildvcs=false -o agentmate ./cmd/agentmate
```

服务版本定义在 `internal/version.Version`。`agentmate version` 会打印版本，daemon 启动时会记录， `GET /healthz` 也会返回。发布构建可在不改源码的情况下覆盖该变量：

```bash
go build -buildvcs=false -ldflags "-X agentmate/internal/version.Version=1.2.3" -o agentmate ./cmd/agentmate
```

在 macOS 上构建时，Apple Silicon 使用 `GOOS=darwin GOARCH=arm64`，Intel Mac 使用 `GOOS=darwin GOARCH=amd64`。安装脚本也支持 Linux 二进制。

## 安装

```bash
./install.sh
```

默认安装脚本所在目录下的 `agentmate`。也可以显式指定二进制路径，例如 `./install.sh --binary /absolute/path/agentmate`。

若要替换现有 hook，使用 `--replace-hooks`：

```bash
./install.sh --replace-hooks
./install.sh --replace-hooks
```

该选项会替换 Claude Code 与 Codex JSON 配置中的整个 `hooks` 对象，移除 `~/.codex/config.toml` 中的 inline hook，并替换 `~/.gemini/config/hooks.json` 中的现有 hook 组。其他设置会保留。每个被修改的配置文件在变更前都会备份为 `*.agentmate-TIMESTAMP.bak`。不使用该选项时，JSON hook 会合并（Antigravity 写入独立的顶层 `"agentmate"` 组并保留其他具名 hook）；若 Codex 已存在 inline hook 配置，安装会中止并提示手动合并。

安装二进制后，也可以直接运行：

```bash
~/.agentmate/bin/agentmate configure-hooks --replace-hooks
```

安装脚本支持 macOS、Linux 与 Windows（使用 install.cmd 调用 install.ps1），会将 AgentMate 复制到 `~/.agentmate/bin/agentmate`。以普通用户运行，无需 `sudo`。安装过程中会输出系统与二进制检查、检测到的 provider、配置备份与 hook 写入情况。Hook 会为 PATH 中检测到的 provider（`codex`、`claude` 和/或 `agy`）配置，并通过可执行文件的绝对路径调用，因此即使 `~/.agentmate/bin` 不在 PATH 中也能工作。

安装完成后会启用用户级登录自启动并立即启动 daemon，重复安装会重启服务。macOS 使用 `~/Library/LaunchAgents/com.agentmate.daemon.plist`；Linux 使用 `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/agentmate.service`，需要可连接的 systemd 用户服务。服务配置替换前会备份为 `*.agentmate-TIMESTAMP.bak`，服务配置与备份权限均为 `0600`。服务使用默认 daemon 参数，不加载 shell 启动文件。

如果服务管理器不可用或启动失败，安装脚本会保留已安装的二进制和 hooks，并提示自启动未完成。可先手动运行 `~/.agentmate/bin/agentmate daemon`；修复后运行 `~/.agentmate/bin/agentmate configure-service` 重试。macOS 从 SSH 等无 GUI 登录会话安装时，可能需要在图形登录后重试。自启动在用户登录后运行，不安装系统级服务，也不启用 Linux linger。

macOS 服务管理：

```bash
# 查看状态、启动或重启
launchctl print "gui/$(id -u)/com.agentmate.daemon"
launchctl kickstart "gui/$(id -u)/com.agentmate.daemon"
launchctl kickstart -k "gui/$(id -u)/com.agentmate.daemon"
# 停止并卸载当前会话中的服务；下次登录仍会加载
launchctl bootout "gui/$(id -u)/com.agentmate.daemon"
# 禁用自启动（若服务正在运行，再执行上面的 bootout）
launchctl disable "gui/$(id -u)/com.agentmate.daemon"
# 查看日志
tail -f "$HOME/.agentmate/logs/daemon.log" "$HOME/.agentmate/logs/daemon.err.log"
```

Linux 服务管理：

```bash
systemctl --user status agentmate.service
systemctl --user start agentmate.service
systemctl --user restart agentmate.service
systemctl --user stop agentmate.service
systemctl --user disable --now agentmate.service
journalctl --user -u agentmate.service -f
```

重新运行安装脚本或 `configure-service` 会再次启用自启动。重启 daemon 会清空内存中的会话状态。若已经手动启动 daemon，请先停止它，再启动受管理的服务，以免占用相同的监听端口。

若要在终端直接运行 `agentmate`，将 `~/.agentmate/bin` 加入 shell PATH。例如在 shell 启动文件中加入 `export PATH="$HOME/.agentmate/bin:$PATH"`。

## 服务更新

Web 面板提供手动检查最新稳定版和服务升级，支持官方用户级安装的 macOS、Linux、Windows 服务。操作仅允许本机同源请求；升级会重启监控服务，清空内存会话状态，但不停止 agent。启动失败会尝试回退旧二进制，不升级设备固件或其他节点。接口、限制和发布约定见 [服务更新](docs/service_updates.md)。

## 运行 daemon

```bash
./agentmate daemon
```

Daemon 默认在 `127.0.0.1:8765` 提供浏览器与 API 服务。Hook 使用私有 Unix socket `~/.agentmate/run/agentmate.sock`，因此修改 `-listen` 不会改变 hook 投递地址。
使用 `-log-level` 设置 daemon 日志级别：`debug`、`info`（默认）、`warn` 或 `error`。例如 `./agentmate daemon -log-level debug` 会包含 HTTP 请求日志。

例如 `agentmate daemon -listen 0.0.0.0:8000` 会在 8000 端口提供浏览器与 API，而 Codex 与 Claude Code hook 仍使用 socket。若要将 hook 发往 HTTP 端点，在启动 agent 的环境中设置 `AGENTMATE_ENDPOINT=http://127.0.0.1:8000/v1/events`，或显式传入 `hook -endpoint`。修改后需重启 daemon 并重新安装更新后的二进制，使已配置的 hook 使用新的 socket 默认值。

在浏览器打开 `http://127.0.0.1:8765/`，首次使用会弹窗要求设置 8～64 个字符的访问密码（首次设置仅限本机）；登录后可查看所有已检测会话的实时面板（若按上文修改了 `-listen`，则使用对应端口）。页面与 `/v1/status` 共用 daemon 的 HTTP 端口，每两秒刷新；已结束会话可用卡片上的“删除记录”单独删除，或用“清理已结束”按当前来源筛选批量清理。只有 `ended` 状态可删除，单轮任务完成、等待输入、超时和离线会话保留；操作不停止 Agent。远程历史仅从当前节点的面板和设备投影移除，来源节点及其他面板记录保留；会话恢复或来源重启后正常显示新状态。清理记录仅保存在内存中。

在“设置 → 访问与服务”中开启“外部访问”，保存后点击“重启服务”，面板会改为监听 `0.0.0.0`，保持原端口。局域网其他电脑使用 `http://服务电脑的局域网IP:8765/` 访问并输入密码。关闭外部访问并重启后恢复 `127.0.0.1`，远程浏览器会断开，需回到本机面板。面板 HTTP 不加密，请仅在可信局域网使用；节点订阅继续使用独立的 HTTPS 接口。

也可直接修改 `~/.agentmate/config.json` 的 `listen`，或用 `-listen` 临时覆盖；显式 `-listen` 优先，使用时页面中的外部访问开关不可编辑。若配置了外部监听但尚未设置密码，本次启动会先退回同端口的 `127.0.0.1`，在本机设密并重启后再开放。

“重启服务”适用于手动运行和系统管理的 daemon，在当前进程内关闭监听、释放设备连接、重新读取配置并初始化服务；会清空监控会话，Agent 本身继续运行。页面会等待服务恢复。密码以随机盐和 PBKDF2-SHA256 哈希保存在配置目录的 `web-access.json`，首次写入及修改使用私有权限，修改前备份；登录 cookie 为 HttpOnly、SameSite=Strict，有效期 24 小时。页面可修改密码或退出登录；修改密码会注销其他浏览器，进程退出后所有登录失效，网页发起的运行时重启保留登录。

## 本地与远程来源

每台机器运行同一个 daemon，本地 hook 接口始终存在。安装时可用 `--skip-hooks` 跳过 agent 配置，或用 `--providers codex,claude,agy` 指定 provider。远程来源初始为空，在面板中添加和删除，分别启停并持久保存。服务对外发布本地数据，面板和设备使用多源汇总。

本地标识固定为 LOCAL；远程名称为 3–8 个字母、数字或下划线，转大写后保持唯一。Session 短名按来源独立分配，设备标题为 `LOCAL*S1`、`WSL*S1`，agent 由图标识别。订阅客户端列表展示连接到本机的节点；设备只能在设备所在节点管理。

Windows 安装使用 `.\install.cmd`，同样支持本地 hooks 和 COM 口设备。Windows + WSL + 远程服务器场景中，三处均安装服务，Windows 添加两个来源并连接设备即可。Windows hooks 的回环端口默认 8768，独立于面板监听；Unix 保留私有 socket。

接入、配置迁移和 API 详见 [统一节点](docs/unified_nodes.md)。服务、远程节点及固件必须配套使用协议 2，不支持旧运行协议。

## 通过蓝牙连接 AgentMate 设备

使用支持 BLE 的固件，将设备切到正常模式。在运行服务的电脑上打开本机面板，进入“设备 → 蓝牙设备连接”，点击“搜索附近设备”。在 30 秒搜索窗口内选择设备，点击“数字验证绑定”，输入设备屏幕显示的 6 位验证码。配对和解除绑定都需要从本机面板操作。

- Windows 使用 WinRT，支持 Windows 10 版本 1709 及以上和 Windows 11。请打开蓝牙，安装与系统架构匹配的发布包。
- Linux 使用 BlueZ。请确认蓝牙适配器已开启、蓝牙服务正在运行，且当前用户有权通过系统 D-Bus 扫描、连接和访问 GATT。若 WSL 无法访问蓝牙适配器，可在 Windows 节点连接设备，再添加 WSL 来源。
- macOS 使用 CoreBluetooth，需要启用 cgo 构建并允许蓝牙访问。

绑定成功后，服务自动重连并加密通信。同一台设备通过已选串口上线时优先使用有线连接，拔线后自动尝试蓝牙。支持 BLE1 的固件可通过已认证的蓝牙连接升级。关闭“启用蓝牙设备连接”会停止扫描并断开蓝牙连接，保留绑定记录。也可用 `-bluetooth-enabled=false` 在本次启动时关闭蓝牙直连。

### 蓝牙固件升级

旧设备先通过 USB 安装支持 BLE1 的固件（AGM-C3 自 v3.2 起）。若设备仍显示串口在线，可保持 USB 供电并取消勾选对应串口，等待有线会话超时后通过蓝牙连接。设备卡片可选择“本地文件升级”或“检查固件更新”。无线升级目标需为 v3.2 或更高版本，安装旧版请使用串口。

确认升级后保持供电和蓝牙连接。进度到 100% 后还要等待校验、重启及自检。提交前可以取消，断开后需从头上传。提交后若暂时无法确认结果，服务会在设备恢复连接时重新核验。只有确认无需继续核验时才使用“结束核验”。

## 蓝牙键盘与鼠标电量

面板“设备”页显示服务所在电脑已连接的蓝牙键盘、鼠标及电量。后台启动时采集一次，之后每分钟更新；网页轮询只读取内存缓存，不触发蓝牙扫描或重复读取。外设数据仅用于本机面板 API，不经远程节点订阅或串口发送给 ESP32，重启不保留。

- macOS：读取系统蓝牙信息和 HID 电量，补充标准 BLE Battery Service 与 Logitech HID++ 电量查询。原生采集需要启用 cgo；首次使用可能需要允许蓝牙访问，Logitech 查询可能需要在“系统设置 → 隐私与安全性 → 输入监控”授权 AgentMate／运行它的程序。拒绝授权时仍显示可识别的设备及原因。仅查询已连接外设，不搜索附近设备或自动配对。
- Linux：通过系统 D-Bus 读取 BlueZ 的设备连接状态和 `org.bluez.Battery1.Percentage`；需运行 BlueZ 并允许当前用户访问系统总线，不依赖 `bluetoothctl` 或 root。
- Windows：使用系统自带 Windows PowerShell、WinRT 和 PnP 电量属性；系统属性缺失时尝试已连接 BLE 设备的标准电量服务。后台执行不打开控制台窗口，不修改执行策略。

设备是否支持电量上报取决于型号和驱动；未提供或未获授权时显示 `--`，不会以 0% 代替未知。0% 是有效读数。低于或等于 20% 的电量突出显示。采集失败保留上次成功结果并标记过期，采集成功后移除已断开的设备。同名设备按系统身份区分；macOS BLE 无法安全匹配同名设备时不分配电量。

`GET /v1/peripherals` 使用面板登录认证，返回 `devices`、`updated_at`、`stale`、可选 `error` 和 `poll_interval_seconds`。设备包含不透明 `id`、`name`、`kind`（`keyboard`／`mouse`／`keyboard_mouse`）、`connected`、可空的 `battery_percent`、可选 `battery_source`、`charging`、`observed_at`、`note`。`observed_at` 表示 AgentMate 采集到该读数的时间，不能保证系统缓存的原始电量更新时间；`stale` 为真时设备的连接状态也是上次结果。蓝牙地址不返回给网页。

验证外设采集与面板：`go test ./internal/peripheral ./internal/httpapi`。本机只读实测可使用 `AGENTMATE_TEST_BLUETOOTH=1 go test ./internal/peripheral -run '^TestHardwareBluetooth$' -count=1 -v`，可能触发系统蓝牙授权提示。

## ESP32 设备

Daemon 默认不打开或探测任何串口。在面板“设备”页的“串口管理”中查看系统串口列表，勾选允许扫描的端口后，daemon 才会每三秒检查这些端口并通过 AgentMate `HELLO` 确认协议。读取列表只枚举系统串口，不打开串口或发送命令。取消勾选会停止该端口的通信、关闭连接并停止后续探测，其他串口继续正常使用。选择保存在节点配置的 `device_ports` 中，重启后保留；已选但拔出的端口仍列出，重新插入后只恢复这些端口的连接。也可用 `-device-ports /dev/cu.usbserialXXXX` 显式指定本次运行的选择；多个端口用逗号分隔，空值停止全部扫描。

`GET /v1/serial-ports` 返回系统串口 `ports`、当前选择 `selected_ports`、`enabled` 与 `configurable`；每个串口包含 `name`、`present`、`selected`、`state` 和可选 `error`。枚举失败时返回顶层 `error` 并保留已选端口，仍可取消选择。`PATCH /v1/serial-ports` 接收 `{"selected_ports":["/dev/cu.usbserialXXXX"]}`，空数组表示停止所有扫描。只允许选择列表中的串口，离线的已选端口可保留。写操作沿用面板登录与同源保护，先安全保存配置，再应用到运行中的设备管理器；成功返回 `200` 表示已取消端口的连接任务均已退出，五秒内未释放完成返回 `504`，选择已保存且后台继续释放，不会重新探测未选中的端口。

正常模式设备通过串口接入后直接校时并同步会话和用量，无需配对。新烧录设备若处于产测模式，面板会提示先完成产测并通过 `AT+MODE=NORMAL` 切换模式。面板还提供 TFT 亮度、灯环亮度、旋转角度、时间待机页预设与自定义 RGB 配色设置，以及临时显示／关闭设备信息页。支持 OTA 的设备可在面板检查官方固件更新、下载较新应用镜像并通过当前串口或蓝牙连接升级，也可选择本地应用 `.bin`；两种方式均可查看进度并在提交前取消。服务校验镜像并在设备重启自检后确认运行版本。旧设备需先烧录支持 OTA 与回滚 bootloader 的基础固件，接口和限制见 [设备协议](docs/device_ui_protocol.md#时间待机页配色与本地串口升级)。

发现流程先检查串口是否存在，再通过 `HELLO` 验证设备协议，最后按设备 ID 更新内存中的历史记录。历史记录不保存串口；不同设备可先后使用同一端口，同一设备也可更换端口。握手确认身份前，历史设备保持离线，不会因曾使用过该端口而显示“识别中”；离线历史记录的 `port` 为空。

`GET /v1/devices` 返回设备状态；`PATCH /v1/devices/{device_id}/settings` 每次接收一项设置，亮度为 0～100 的整数百分比，如 `{"tft_brightness":75}`、`{"led_brightness":25}` 或 `{"rotation":90}`。`POST /v1/devices/{device_id}/show-info` 接收 `{"seconds":10}`，允许 0～60 秒，0 关闭，省略 seconds 时默认 10 秒。写操作排队后返回 `202`，再读取设备列表查看结果。设备写接口要求面板密码登录且 Origin 与 Host 同源，开启外部访问后可从局域网管理本节点设备。

烧录固件前可在设备卡片点击“安全移除”：daemon 会停止该端口的同步和心跳、关闭串口，并暂停自动探测。状态变为“已移除，可烧录”后即可使用烧录工具，其他设备与会话监控继续运行。烧录完成并关闭工具占用的串口后，点击“重新连接”，或拔出再插入即可恢复。拔插恢复依赖三秒扫描观察到端口消失后重新出现；短暂拔插未被观察到时可用按钮恢复。暂停仅保存在当前 daemon 的内存中，重启后恢复已选串口的自动连接。安全移除、重新连接、拔插和服务重启均不会将未选中的串口加入扫描范围。

`POST /v1/devices/{device_id}/eject` 与 `POST /v1/devices/{device_id}/reconnect` 均接收 `{}`，使用相同的本地同源限制。移除等待串口关闭和连接任务退出后返回 `200`，重复移除已释放设备也返回成功；五秒内未完成则返回 `504` 并继续暂停，设备显示 `ejecting`，可稍后重试。关闭失败也保持暂停，不误报为已释放。重新连接返回 `202`，恢复自动探测后通过设备列表查看上线状态；释放尚未结束时返回 `409`，未知设备返回 `404`。设备列表增加 `released`、`ejecting` 状态及 `can_eject`、`can_reconnect` 操作能力字段。

安全移除只作用于该 ID 当前已识别的连接，或重试它已有的释放操作；仅有离线历史记录时返回 `409`，不会影响同一端口上的另一台设备。暂停属于串口，设备卡片上的释放状态来自独立的暂停记录。重新连接解除该 ID 发起的串口暂停；没有暂停记录时仅唤醒正常扫描。恢复后以新握手返回的 ID 为准，不要求接入原设备。

服务端使用扩展后的协议 **2**：SESSION 包含项目目录名、主机短名和 Session 短名，TIME 包含当前 UTC 偏移，USAGE 包含重置时刻的 UTC 偏移，用量通过 BEGIN／END 整批提交，刷新时保留原画面。时区／夏令时变化和每 30 分钟会重新校时。字段、接口与验证方式见 [设备 UI 协议适配](docs/device_ui_protocol.md)。

页面还会显示 Codex 账号配额窗口：已用百分比与重置时间。AgentMate 通过本地共享 Codex app-server 的 Unix socket 每分钟读取一次 `account/rateLimits/read`，并在 `/v1/codex-usage` 提供缓存结果。这需要本地 Codex app-server 正在运行，且 Codex 登录能提供 ChatGPT 速率限制。若任一条件不满足，配额区域会显示不可用；会话监控仍会继续。

每个会话面板还可单独显示上下文窗口占用，与账号配额无关。对 Claude Code，`configure-hooks` 会安装 AgentMate 的 `statusLine` 包装器，转发 Claude 的 `context_window.used_percentage`，然后用原始 JSON 输入执行已有的 status-line 命令。Claude 的百分比在首次模型响应前以及 compaction 后短暂不可用。对 Codex，AgentMate 订阅本地共享 app-server 中已加载的 thread，并通过 `thread/tokenUsage/updated` 获取最新上下文读数与模型窗口大小。无法订阅的独立 Codex 会话，以及未上报窗口大小的会话，会显示「未知」而不是估算百分比。可选的 `context_usage` 对象会出现在 `/v1/status` 与 `/v1/sessions`；`POST /v1/context-usage` 通过现有本地事件传输接收 Claude status-line 读数。

Codex 可能需要通过 `/hooks` 检查并信任新 hook。

## 手动测试事件

```bash
curl -X POST http://127.0.0.1:8765/v1/events \
  -H 'Content-Type: application/json' \
  -d '{"provider":"codex","session_id":"demo-1","event":"working","cwd":"/tmp/demo","project":"demo"}'

curl http://127.0.0.1:8765/v1/status
curl http://127.0.0.1:8765/v1/sessions
```

Hook 命令从 stdin 读取 provider payload，不改变 agent 的正常行为（Codex 与 Claude Code 从不写入 stdout；Antigravity 按其 hook 协议在 stdout 返回空 JSON 对象 `{}`）：

```bash
printf '%s' '{"session_id":"demo-1","cwd":"/tmp/demo","hook_event_name":"SessionStart"}' \
  | ./agentmate hook --provider codex
```

会话状态仅保存在内存中。新会话初始为 `initializing`；`SessionStart` 变为 `ready`，prompt、模型调用与工具活动变为 `working`。`Stop`、`Interrupt` 或上报的任务失败分别变为 `task_success`、`task_canceled`、`task_failed`，从服务收到结果起展示一分钟后回到 `ready`；新一轮任务等有效状态可以提前覆盖。心跳不会延长展示时间。`PermissionRequest` 对应 `permission_required`，`SessionEnd` 对应 `ended`。对本地共享 app-server 中已加载的 Codex 会话，AgentMate 还监听 `thread/status/changed`：`waitingOnUserInput` 对应 `waiting_for_input`，`waitingOnApproval` 对应 `permission_required`。等待期间同一轮的迟到工具 hook 不会覆盖状态，回答或授权后恢复工作；连接建立或恢复时会读取当前状态，补上已经发出的请求。无法连接共享 app-server 的独立 Codex 会话仍依赖 hook，不能仅凭工具活动识别输入请求。`thinking` 已预留为工作中的特殊状态，当前 provider 不产生该状态；显式的 `waiting_for_input` 事件仍可供其他客户端使用。独立的可选 `last_task` 对象会在后续工作与 session 结束后保留最近一次任务结果：`status`（`completed`、`cancelled` 或 `failed`）、可选 `turn_id`、`finished_at` 与可选 `message`。设备直接接收任务完成态；服务端与固件使用一致的协议 1 字段，不做旧格式降级。Codex 的 `Stop` 表示完成，`Interrupt` 表示取消；Claude Code 的 `StopFailure` 表示失败；Antigravity 通过 `SessionStart`、`PreInvocation`、`PostToolUse`、`PostInvocation` 与 `Stop` 上报状态，并由 `Stop` 的 `terminationReason`／`error` 区分完成、用户取消与失败（为不干扰权限审批，不注册 `PreToolUse`；暂不上报上下文占用与独立权限等待）。未产生失败 hook 的 Codex 连接失败无法仅凭 hook 分类，因此 AgentMate 不会从静默推断结果。Codex 的 `Stop` hook 之后也可能被另一个 Stop hook 继续。

Claude Code 原生工具授权没有批准或手动拒绝后的即时结果 hook。批准后若工具仍在执行，`permission_required` 可能持续显示到工具完成；详见 [Claude Code 工具授权后的状态延迟](docs/session_state_transitions.md#claude-code-工具授权后的状态延迟)。

`working` 或 `thinking` 状态下，若五分钟内没有新事件，会话会变为 `stale`（状态近期未更新）；可在 Web 面板的“会话设置”中按分钟修改无响应超时，保存后立即应用于本地会话，并写入本机配置，重启后保留。远程会话的超时由对应节点配置决定。也可用 `-session-timeout` 临时覆盖本次启动的阈值；显式启动参数优先于保存的配置，运行期间仍可通过面板修改。空闲的 `ready` 与用户操作状态不会仅因时间流逝而变为 stale。AgentMate 在 `SessionStart` 时将 Codex、Claude Code 与 Antigravity CLI（`agy`）会话关联到 CLI PID，对没有 PID 的会话每五秒重试发现，并以相同间隔检查关联进程。若进程退出但没有 `SessionEnd` hook，下一次检查时会话会变为 `ended`。在 Linux 上，当 hook 通过共享 server 运行或不在 CLI 进程树内时，AgentMate 会搜索 `PWD` 与会话工作目录匹配的 CLI 进程；仅当该目录能唯一确定一个 CLI 进程树时才关联 PID。多个匹配的 CLI 树、不支持的平台或无法访问的进程信息会导致 PID 不可用，这些会话依赖生命周期 hook 与现有的 working 会话超时。升级后请重新运行 `configure-hooks`；已有 AgentMate hook 条目会更新，且不会移除其他 hook。

蓝牙键盘与鼠标区域可勾选“显示到设备”，最多四台；选择保存后同步到本节点所有支持蓝牙电量页的 AGM-C3（固件 v3.0 起）。电量按 30%／60% 分级，旧固件保留原功能。
