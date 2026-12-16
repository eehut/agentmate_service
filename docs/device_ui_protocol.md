# 协议 2 主机与会话标识

服务与固件必须同时升级。HELLO 请求及响应的协议版本为 2。AT+SESSION 的原 13 个字段后追加 host_label、session_short_name，共 15 个字段；GET 查询同样返回 15 个字段。

host_label 为 LOCAL 或用户配置的 3–8 位大写字母、数字、下划线。session_short_name 为 S 加 1–4294967295 的无前导零十进制编号。传输 key 保持全局唯一，显示短名按来源独立编号。主机名变更递增 session revision，不改变传输 key；来源节点重启通过 source_epoch 隔离旧事件与投影。

设备 session 标题为 LOCAL*S1 / WSL*S1，保留 provider 图标。设备容量和其他字段规则如下。

# 一期设备 UI 的服务端适配

## 范围与字段

服务端与 ESP32 固件共同使用协议主版本 **2**。不协商旧字段，也不按固件版本降级任务状态。产测模式只识别并提示用户切换 NORMAL。

| 指令 | 字段顺序 |
| --- | --- |
| SESSION | epoch, key, rev, provider, state, last_task, finished_at, task_seconds, ctx_used, ctx_window, ctx_pct_bp, ctx_updated_at, project_name, host_label, session_short_name |
| TIME | unix_ms, utc_offset_minutes |
| USAGE | epoch, provider, metric_key, window_key, used_bp, reset_at, window_seconds, updated_at, reset_utc_offset_minutes |

- 项目名取 CWD 最后一段；缺 CWD 时取 Project 最后一段。清除控制字符和无效 UTF-8，按字符边界截至 64 个 UTF-8 字节。只保留 ASCII 字母、数字及 `-_.~`，其他字节用 `%HH` 编码；未知项目名也保留末尾空字段。目录名变化参与 payload 比较并递增 revision。完整父路径不会发送给设备。
- Codex 与 Claude 的四个 context 字段在已知时发送数字，未知时发送四个 `?`；两者都追加项目名。协议保持 2，要求服务端与固件同步升级；Codex 四字段全空保留为不支持语义。
- Codex session 页图标下方每 5 秒切换配额组（5 小时／7 天剩余）与上下文组（已用百分比、已用／窗口 token 数）；未知上下文显示灰色 `--`。
- TIME 发送 UTC Unix 毫秒和主机当前时区偏移，响应必须是 `+TIME:<unix_ms>,<uptime_ms>,<offset>`；不接受旧的两字段响应。响应 offset 必须匹配请求。
- USAGE 的 primary／secondary 窗口使用秒表示时长；offset 根据主机时区在 reset_at 对应时刻计算，支持重置时间跨越夏令时。reset_at 未知时 offset 为 `-`。used_bp 未知时仍保留已知窗口时长、reset_at 和 offset；采集不可用时清除设备用量。
- 串口命令和单行响应上限为 **512 字节，包含 CRLF**；仅允许 ASCII 线上内容。打开 CH340 时释放 DTR／RTS，防止板卡持续复位；发现前仍清空启动输入。

## 同步与时区

首次连接／重连接：HELLO → TIME → SYNCBEGIN → SESSION → SYNCEND → USAGEBEGIN／USAGE／USAGEEND（无记录时 USAGECLEAR）。LIST 查询用于对账与 revision 恢复，可穿插在同步步骤之间。连接后不重放历史事件；心跳间隔 10 秒；每分钟对账一次。

每 30 分钟、主机时区变化或当前夏令时偏移变化后重新发送 TIME，并强制刷新用量。macOS／Linux 每秒重新检查 `/etc/localtime` 内容，避免 Go 的 time.Local 缓存忽略系统设置变化；配置 TZ 环境变量时优先使用 TZ。时区读取失败时保留最近一次有效时区。其他平台安全回退到 time.Local。

初始化失败会关闭连接并按现有退避重新发现，避免设备长期卡在 degraded。

## 无闪烁的用量刷新

正常采样刷新不先清空记录。服务端发送 `AT+USAGEBEGIN=<epoch>,codex,<sync_id>`、完整 USAGE 列表和 `AT+USAGEEND=<epoch>,codex,<sync_id>`。序号在同一服务进程内按设备递增，与 Session 的同步序号分开；只有 END 成功才保存同步指纹。

固件暂存目标 provider 的完整新快照，保留其他 provider 的条目和已发布画面，END 时一次替换；未再次发送的窗口随提交移除。任一记录出错则不发送 END，连接按现有 degraded／退避流程重建；固件拒绝失败批次，超时、HELLO、断线和 CLEAR 丢弃暂存。采集不可用或无可发送记录仍用 USAGECLEAR。

同页百分比变化只局部重绘；数据仅更新时间戳而文字不变时不提交像素。5 小时／一周标题为 19 px，保留竖线，去掉横线及“重置时间”标签。5 小时只显示 HH:mm；一周日期和时间分别显示在两行。

## 亮度百分比

面板、GET /v1/devices 的 settings 和 PATCH settings 的 tft_brightness／led_brightness 均使用 **0～100 的整数百分比**，例如 75 表示 75%。服务端直接发送 `AT+TFTBRIGHT=75`／`AT+LEDBRIGHT=25`，查询也返回百分比；小数、负数和大于 100 的值无效。旋转角度继续使用 0／90／180／270 度。

固件在调用驱动和保存 NVS 时转换为 0～255 原始值；读取已有 NVS 不改写，升级保留原来的实际亮度。信息页和串口查询共用相同的取整函数；0～100 的任何配置都能精确回读该百分比。产测专用临时驱动命令不属于普通配置。

## 设备信息页

面板的“配置设备”窗口增加显示 10 秒和立即关闭按钮。

`POST /v1/devices/{device_id}/show-info`，Content-Type 为 application/json：

```json
{"seconds":10}
```

- seconds 可省略（默认 10）；范围 0～60，0 关闭。
- 只允许本机回环且 Origin 与 Host 同源的请求。
- 在线设备入队返回 202；设备离线返回 503；设备未就绪或另有操作待处理返回 409；参数错误返回 400。
- 202 表示已入队，应用错误从 GET /v1/devices 的 error 字段读取。信息页会被固件中的新注意事项抢占，或在到期后自动关闭。
- 串口层发送显式 `AT+SHOWINFO=<seconds>`；INFO? 保持文本查询用途。

## 验证

```sh
# macOS 默认临时目录可能使 Unix socket 测试路径超过系统限制。
TMPDIR=/tmp go test ./...
TMPDIR=/tmp go test -race ./internal/device ./internal/httpapi
go build -buildvcs=false -o /tmp/agentmate-service-check ./cmd/agentmate

# 仅在该端口没有其他进程占用时运行；测试使用独立 epoch 并清理测试数据。
AGENTMATE_TEST_PORT=/dev/cu.usbserial-10 go test ./internal/device -run TestHardware -count=1 -v
AGENTMATE_TEST_PORT=/dev/cu.usbserial-10 go test ./internal/httpapi -run TestHardwareDeviceHTTP -count=1 -v
```

自动测试覆盖中文／特殊字符编码、UTF-8 截断、目录 revision、AT 行长度、未来重置夏令时、未知百分比、时区重载与刷新、严格 TIME 响应、信息页排队／校验／同源限制。

以下实机记录对应此前的协议/UI 改动。本次协议 2 的主机标识扩展已通过自动测试与构建，尚未烧录验证。

此前已在 ESP32-C3 的 NORMAL 模式验证 SESSION 的 GET 往返、TIME 偏移、primary／secondary 用量（含未知百分比）、信息页显示／关闭、重新握手后的完整同步。HTTP 实机测试运行真实设备管理循环，验证发现、初始化、信息页入队／执行和心跳；不会安装 hook 或更改用户配置。

亮度百分比更新已通过全部 Go 测试、设备与 HTTP 包竞态检查，以及固件主机 sanitizer 测试。实机验证 0／1／25／50／75／99／100 设置回读，-1／101／255 拒绝，升级读取既有 NVS，37% 背光／19% 灯环的设备重启保存；安装后的服务端 HTTP 设置与面板百分比显示也已检查。最终恢复测试前的显示百分比。

用量批次更新已通过全量 Go 测试及设备／HTTP 包竞态检查。实机通过原子批次指令、幂等重试、格式与容量失败、保持心跳的 30 秒批次超时、断线恢复，以及 Go 服务端连续提交 12 批用量和移除窗口。新服务端与固件已安装并恢复在线。实际 C 渲染预览与主机测试确认静态用量页提交 0 像素、数字变化仅局部重绘，跨年及单档一周布局位于安全圆内。

设备默认容量为 8 个会话和 4 条用量记录，以 HELLO 实际报告值为准；每个 provider／metric／window 组合占一条用量记录。服务端据此限制会话投影和用量下发，面板显示同一报告值。

## 会话容量优先级（2026-10-03）

容量裁剪：等待授权／输入同级最高，其次成功／失败／取消，再次工作／思考／stale，最后 ready／initializing／offline。同组按 provider＋session ID 稳定排序；设备仅轮播最高组，所有子页 10 秒，灯环跟随当前会话。EVENT 保留去重和关闭信息页，不增加额外切页或闪光。协议字段与容量 8／4 不变。

该优先级调整已通过设备包与全量 Go 测试，更新本机已安装二进制并恢复 LaunchAgent；实机 API 显示 online、容量 8／4、50% 背光和 30% 灯环。固件主机与实机测试验证 10 秒组内轮播、等待组新增不抢切及灯环跟随当前会话。

## 时间待机页配色与本地串口升级

协议主版本保持 2；连接初始化时查询可选的 `CLOCKTHEME?`、`CLOCKRGB?` 和 `OTA?` 能力。旧固件返回 `UNKNOWN_COMMAND`／`UNSUPPORTED_FEATURE` 时仍照常同步会话，面板禁用对应功能。其他查询失败记录诊断并保持现有设备功能。

在“配置设备”中选择暖琥珀 `AMBER`、白色 `WHITE`、薄荷绿 `MINT` 或 Codex 紫色 `CODEX`。支持自定义 RGB 的设备还可使用颜色选择器：`AT+CLOCKRGB=<r>,<g>,<b>` 的三个通道为 0～255 整数，保存后自动启用 `CUSTOM`；`AT+CLOCKRGB?` 查询已保存颜色，切换预设仍保留该值，`AT+CLOCKTHEME=CUSTOM` 可恢复。黑色也是合法值。配色仅影响时间日期待机页，由设备保存 NVS，服务读取主题与 RGB 回显确认。旧固件仍可使用四套预设，隐藏自定义颜色控件。

- `PATCH /v1/devices/{device_id}/settings` 使用 `{"clock_theme":"MINT"}`，每次只能提交一项设置。非法主题返回 400，不支持返回 422，离线返回 503，忙碌返回 409，成功入队返回 202。
- `PATCH /v1/devices/{device_id}/settings` 也接受 `{"clock_rgb":{"r":18,"g":171,"b":239}}`，或 `{"clock_theme":"CUSTOM"}` 恢复保存的自定义颜色；RGB 三通道必须完整且为 0～255 整数，不接受额外字段。状态码与预设设置一致。
- `GET /v1/devices` 保留原整数 `settings`，新增顶层 `clock_theme`、`clock_rgb`（`{"r":18,"g":171,"b":239}`）、`ota` 和最近一次 `upgrade`；未知能力省略。升级中设备状态为 `upgrading`，关闭配置和安全移除操作。

自定义配色测试覆盖通道边界、非法请求／响应、保存失败、旧固件兼容、离线历史和面板颜色转换。停止占用串口的 daemon 后，可用 `AGENTMATE_TEST_PORT=<串口> go test ./internal/httpapi -run '^TestHardwareClockRGBHTTP$' -count=1 -v` 验证实际 HTTP 入队、RGB 回读与预设／CUSTOM 切换；测试结束恢复原有 RGB 和主题。

设备卡片的“本地文件升级”打开独立弹窗，选择本地应用 `.bin` 并点击“上传并升级”。设备状态轮询保留文件控件与选择结果；设备离线时禁用上传，恢复在线后可继续。不接受 ZIP、合并 Flash 镜像、bootloader、分区表或字库。服务检查 ESP32-C3 镜像头、应用描述符、工程名与版本，从描述符读取目标版本，并对原始文件计算 SHA-256。文件大小以设备 `OTA?` 报告容量为准，HTTP 上传额外限制为 4 MiB。允许同版本重刷与降级，面板提交前展示当前／目标版本并确认；已有 READY 镜像在重新上传前丢弃。

| 接口 | 请求 | 响应 |
| --- | --- | --- |
| `POST /v1/devices/{device_id}/upgrade` | `Content-Type: application/octet-stream`，正文为应用镜像 | 202，异步任务；参数错误 400、上传超限 413、不支持 422、忙碌 409、离线 503 |
| `POST /v1/devices/{device_id}/cancel-upgrade` | `Content-Type: application/json`，正文 `{}` | 202，请求取消；没有可取消任务或已进入提交／重启阶段返回 409 |

写操作沿用面板认证与同源校验；未配置面板认证的接口只接受本机同源请求。任务的阶段、实际传输字节、总字节、目标版本、时间和错误从 `GET /v1/devices` 读取；记录仅在服务内存中保存，重启清除。

每个设备在自己的串口工作协程中独占升级，其他设备继续运行。准备阶段等待 `OTABEGIN` 最长 30 秒且不自动重发；收到 OK 后逐字节等待 `C`，以 XMODEM-1K/CRC stop-and-wait 上传。CRC 校验全部 1024 字节数据区（末块用 `0x1a` 填充），块号从 1 开始并按 8 位回绕；NAK／控制字节超时原样重传，最多 10 次。传输时暂停该设备心跳、同步、文本查询和其他操作。

EOT 的 ACK 仅表示接收完成。服务继续等待最多 40 秒的终态文本，确认 READY 的版本、长度、接收量一致且无错误后才发送 `OTACOMMIT`；终态超时可在清理窗口结束后查询确认。取消在包边界发送 CAN CAN，不在二进制阶段插入 AT 命令；进入提交阶段后不可取消。传输失败或断开会关闭原工作连接并重新发现；准备响应不明、包写入中断或未收到终态时，额外等待 40 秒再探测，避免 HELLO／心跳污染二进制接收。

COMMIT 响应丢失时仍等待设备重启，35 秒后重新 HELLO，越过设备 30 秒启动自检／回滚窗口，再检查身份与实际版本并重新同步。版本不符显示可能回滚，无法重新发现显示验证失败；不将 EOT ACK、提交 OK 或短暂发现新版本当作成功。

旧固件需先通过烧录工具安装支持串口 OTA 的基础应用（设备端自 `v2.1` 起）以及启用应用回滚的 bootloader；应用 OTA 无法替换 bootloader。升级保留 NVS 配置与字库。本地文件升级保留同版本重刷与降级；在线升级只接受较新稳定版。

自动测试覆盖四种配色往返、能力兼容、镜像身份与容量、CRC 标准向量、分块填充／回绕／原样重传、取消与重试上限、失败不提交、READY 后提交与重发现、回滚／身份变化、队列关闭、HTTP 校验及同源限制。本次未执行真机固件升级。


## 在线检查与下载升级

设备卡片提供“检查固件更新”，检查后若有适合设备的较新稳定版，显示“下载并升级到 …”。支持手动检查和[后台定期检查](service_updates.md)，页面轮询只读本地缓存。每台设备可以单独开启闲时升级。本地文件弹窗继续使用独立控件，自动刷新保留已选择文件。

AGM-C3 v3.3 起，服务在心跳时同步变更的 `AT+FWNOTICE=v4.0` 或 `AT+FWNOTICE=-` 提示。待机时钟显示目标版本，信息页标注 NEW。旧设备继续在面板查看更新。设备只保存临时提示，断开会话时清除。

固件来自官方发布仓库的 `device/<HELLO 型号>/v<major>.<minor>/`。检查读取 main 的固定提交，所有目录、校验文件和应用下载均绑定该提交；忽略预发布、非目录和不符合设备版本格式的条目。选择数值最大的稳定版本，要求提供 `agentmate-<型号>-v<major>.<minor>.bin` 与唯一、有效的 SHA256SUMS 校验值。仅更新应用，不下载完整烧录 ZIP。

| 接口 | 请求 | 响应 |
| --- | --- | --- |
| `GET /v1/devices/{device_id}/update` | 无 | 200，本地检查缓存与基于当前设备状态计算的可升级性 |
| `POST /v1/devices/{device_id}/update/check` | JSON `{}` | 200，检查结果；无已发布固件为正常结果，网络或发布元数据错误返回 502 |
| `POST /v1/devices/{device_id}/update/upgrade` | JSON `{"target_version":"<检查返回的版本>"}` | 202，异步下载并串口升级任务 |

`GET /v1/devices` 同时包含每台设备的 `firmware_update`：型号、当前版本、最近检查时间、最新发布（版本、固定提交、文件名、长度、SHA-256、说明链接）、`available`、`can_check`、`can_upgrade`，以及检查中、无发布、检查错误和不支持原因。读操作遵守面板登录策略；写操作还要求同源。

在线升级必须先成功检查，并且目标版本等于缓存版本且高于当前运行版本。离线、忙碌、设备容量不足或没有 OTA 能力时不启用下载升级。下载任务重新检查发布内容；提交、文件、校验或最新版本变化时终止，并提示重新检查确认。错误检查会清除旧缓存的可升级发布，避免使用过期结果。

后台网络准备期间串口工作协程继续心跳和会话同步，同时拒绝重复升级、配置与安全移除。任务阶段增加 `checking_release`、`downloading`、`verifying_download`；`received` 表示当前阶段完成的字节数。下载最多等待 5 分钟，大小限制为声明大小和 4 MiB，验证真实长度、整文件 SHA-256、ESP32-C3／AgentMate 镜像身份与描述符版本。全部成功后才入队既有独占串口流程；下载失败不会发送 OTABEGIN。下载也可通过 `cancel-upgrade` 取消，断开设备或停止 daemon 会取消后台请求并等待任务退出。

在线升级不支持降级或同版本重刷；本地文件升级继续支持。发布检查、缓存与下载任务仍只保存在内存中，服务重启后需重新检查。

测试覆盖固定提交请求、版本数值排序、型号隔离、缺失／重复校验值、下载损坏／截断／超限、发布变化、取消／断线／停机、下载期间心跳、重复请求、旧固件能力与容量限制、登录／同源校验，以及面板检查／确认／进度／取消交互。可使用 `AGENTMATE_FIRMWARE_LIVE=1 go test ./internal/device -run TestLivePublishedFirmwareImage -count=1 -v` 做官方仓库只读检查、下载与镜像验证；该测试不打开串口或烧录设备。


## 蓝牙外设电量显示

`GET /v1/peripherals` 新增 `selected_ids`（有序 ID 列表）和 `display_configurable`。
`PATCH /v1/peripherals/display` 接收 `{"selected_ids":["id1","id2"]}`，最多四个不重复、已知的键盘／鼠标 ID；空数组取消全部显示。
写接口要求登录和同源，非法选择返回 400，保存失败返回 500，不发布半成品配置。
选择以私有权限保存到配置目录的 peripheral-display.json，保留设备身份和名称，不持久化电量；作用于本节点所有支持该功能的 USB 设备。
已选择但断开的设备保留为未知项；采集失败或超过三分钟未更新时不把旧百分比下发到硬件。
设备连接后查询 AT+BATTERY? 能力；固件 v3.0 起支持容量 4。服务以 `AT+BATTERY=<epoch>,<count>,<kind>,<percent>,<connected>,<encoded-name>...` 原子替换，
名称截断到最多 24 UTF-8 字节并按 URL 路径编码，未知为 -。选项或读数变化立即同步，相同快照每分钟续发，新 SYNC 后强制重发。
设备两档分界为 30% 和 60%，0% 为有效低电量，断开不下发旧读数。没有选择或所有读数未知时跳过待机电量页。
旧固件查询不支持时不再发送新命令，服务和原会话投影仍正常工作。

## BLE1 蓝牙固件升级

控制命令使用带响应写入。macOS 上，仅固件 DATA 分片在外设支持、分片长度合规且 CoreBluetooth 有发送额度时使用无响应写入，否则使用带响应写入。每个 512 字节块仍需等待设备写入后的加密确认。若确认超时，本次升级后续分片全部改为带响应写入。

接口沿用 `POST /v1/devices/{id}/upgrade`（本地）、`update/upgrade`（官方）和 `cancel-upgrade`。本地上传按镜像描述符读取版本和 ELF 摘要，在线升级继续复核发布元数据和下载哈希。两个入口均检查当前连接和容量。通过蓝牙只能安装 v3.2 及以上目标。面板的本地入口读取 `ota.ble_block`，在线入口读取 `firmware_update.can_upgrade`。仅查询到 XMODEM 能力时提示先通过串口安装基础固件。

BLE 连接先完成认证和会话加密。服务在原 `AT+OTA?` 外单独查询 `AT+OTACAP?`，要求 BLE1、块长 512、相同槽容量和有效的写入限制。分片写入上限取设备报告与本机写限的较小值。DATA 帧为 A5 01、8 字节传输 ID、4 字节偏移、2 字节长度（均小端）及原始固件块，通过现有 GCM 帧加密和分片。仅按对应 ID 的 ACK 推进进度。确认超时只重发整块，最多两次，每次重新加密。部分分片写失败时关闭连接，设备释放接收状态。目标设备在准备至提交期间独占传输，不可被有线连接抢占、暂停、重新配对或解除绑定。

服务核对 OTAEND 的 READY 后，在配对存储旁以私有权限保存 `devices.json.ota`，其中仅含待确认设备、型号、目标版本、目标槽、ELF 摘要和开始时间。进入 committing 后不再接受取消。重启断开不会清除任务，重新认证的 BLE 连接或已选串口可用 `AT+OTARUN?` 确认运行槽、VALID 与 ELF 摘要，并核对设备身份和版本。90 秒后仍无结果进入 `unconfirmed`，保留 `upgrade.pending_verification`，重连后继续核验。确认前阻止再次升级。管理员可以同源 POST `/v1/devices/{id}/dismiss-verification` 主动结束未确认核验，不会重新提交或将结果标为成功。

回归可运行 `go test ./internal/device -run TestEncryptedBLEUpgrade` 和 `node tests/monitor_ui_test.cjs`。实机测试会写入指定设备，仅在准备好测试镜像并停止占用连接的服务后，设置 `AGENTMATE_TEST_BLE_OTA_ID`（已配对的完整设备 ID）及 `AGENTMATE_TEST_BLE_OTA_IMAGE`（应用文件绝对路径）。需要先验证传输中取消和从头重试时，额外设置 `AGENTMATE_TEST_BLE_OTA_CANCEL=1`。运行 `go test ./internal/device -run '^TestHardwareBLEOTA$' -count=1 -timeout=17m -v`。
