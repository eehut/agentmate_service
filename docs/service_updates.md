# 服务检查更新与升级

Web 面板的“服务更新”区域提供手动检查和升级。更新来自公开的 [AgentMate 发布仓库](https://git.eehut.com/agentmate/agentmate_release)。仅选择最新稳定版，不支持降级、预发布或远程节点升级。

自动升级要求 daemon 由官方用户级安装管理，二进制位于 `~/.agentmate/bin/`，并由 macOS LaunchAgent、Linux systemd 用户服务或 Windows 登录任务运行。首版覆盖这三个系统的 amd64 和 arm64。手动启动和其他安装位置仍可在受支持的平台检查版本，自动升级返回不支持原因。

## 自动检查与闲时升级

默认开启检查。服务启动后随机等待 1 至 5 分钟，之后每 12 小时检查一次，查询失败 30 分钟后重试。只检查本机服务和本机在线设备。按型号共享固件结果，设备恢复在线后会补查过期结果。面板关闭时仍可检查。

在本机面板的服务更新设置中开启服务闲时升级，在设备卡片逐台开启固件闲时升级。两者默认都关闭。关闭自动检查会暂停两者，保留原选择。设置保存在私有文件 `~/.agentmate/updates/policy.json`。会话仍只存在内存中。

每 10 秒采样本机及订阅会话。连续 10 分钟没有工作、思考、等待输入、等待授权、初始化或状态不明的会话，才尝试安装。心跳与面板轮询不刷新闲时计时。重启、配对、升级或等待启动核验期间不启动新任务。优先处理服务，一次只启动一项。下载校验后若恢复工作或关闭授权，会推迟安装。传输开始后请保持设备供电和连接。真实安装失败后请在面板查看结果并手动重试。

## HTTP 接口

接口位于面板的 HTTP 监听地址，要求先通过面板密码登录并携带登录 cookie。GET 要求连接和 Host 均为本机回环地址；POST 另外要求 `Origin` 与请求 Host 同源。Unix socket hooks 和远程订阅接口不提供更新操作。所有响应禁止缓存。

| 请求 | 请求体 | 成功返回 |
| --- | --- | --- |
| `GET /v1/update` | 无 | `200`，本地缓存的检查结果和最近一次升级状态；不访问发布仓库 |
| `POST /v1/update/policy` | `{"target":"service","enabled":true}`，目标也可为 `check` 或本机设备 ID | `200`，保存后的策略 |
| `POST /v1/update/check` | `{}` | `200`，最新稳定版信息；45 秒检查超时（包含四次元数据请求），单次 TLS 握手最多 20 秒 |
| `POST /v1/update/upgrade` | `{"target_version":"<检查返回的版本>"}` | `202`，已接受的异步任务，包含 `id`、`target_version` 和 `phase` |

POST 请求必须使用 `Content-Type: application/json`，拒绝未知字段、多个 JSON 值和非对象请求。升级版本必须等于最近成功检查返回的最新稳定版，且高于当前版本；服务会重新检查，发布内容变化时返回 `409`，需要重新确认升级。

状态响应包含 `current_version`、`platform`、`available`、`can_upgrade`，以及可选的 `checked_at`、`latest`、`check_error`、`unsupported_reason` 和 `operation`。`latest` 包含版本、固定提交、包名、SHA256 和发布说明链接。任务包含 ID、目标/原版本、阶段、开始/更新时间和可选错误；内部 PID、健康检查地址不暴露。

Windows 面板通过后台查询确认登录任务、安装路径和进程 ID。查询最长 15 秒，进行中返回 `managed_check_pending: true`，此时隐藏升级按钮。轮询复用同一次查询，成功结果缓存 60 秒，失败结果缓存 15 秒。提交升级时重新查询，独立升级程序在停服前再次核验。版本查询和登录任务检查可以串行执行，更新 POST 接口的响应写入期限为 70 秒。

若旧版在 Windows 上检查更新时反复出现 `powershell.exe failed: exit status 1`，且已确认是计划任务查询超时，请下载包含修复的对应架构安装包，解压后在当前用户的 PowerShell 中运行 `.\install.cmd -SkipHooks`。安装会重启服务并保留已有 hooks。重新打开本机面板，等待登录任务检查完成，再点击“检查更新”。

面板将本次版本检查结果与历史升级记录分开显示。已结束的任务标为“上次升级”并显示记录时间；历史失败不会覆盖本次检查成功、发现新版本或检查失败的提示，也不会阻止再次升级。

错误状态：`400` 请求格式错误；`403` 非本机同源；`409` 重复升级、版本/发布信息变化或待恢复事务；`422` 安装方式不支持自动升级；`502` 检查或准备请求失败；`503` 更新模块不可用。异步下载、安装和回退错误通过任务状态返回。

例如检查更新：

```sh
curl -b /path/to/private-cookie-file -X POST http://127.0.0.1:8765/v1/update/check \
  -H 'Origin: http://127.0.0.1:8765' \
  -H 'Content-Type: application/json' -d '{}'
```

## 执行与恢复

升级阶段为 `downloading`、`verifying`、`installing`、`restarting`，必要时进入 `recovering`，最终为 `succeeded`、`rolled_back` 或 `failed`。面板每两秒读取本地状态；服务重启期间暂时断线会显示等待重启，恢复后继续展示结果。

下载固定在检查时的仓库提交，要求 HTTPS 和同来源重定向，验证整个包的 SHA256。压缩包上限 64 MiB，二进制上限 128 MiB，展开内容上限 256 MiB，最多 4096 个条目。只提取预期位置的普通二进制，拒绝路径穿越、符号链接、硬链接、重复文件和版本不匹配；不执行包内安装脚本。下载或校验失败不会停止现有服务。

候选程序在私有目录中保存，macOS／Linux 保留 `0700` 执行权限，Windows 使用当前用户与 SYSTEM 的 ACL；保护普通配置的 `0600` 权限不用于可执行文件。若旧版升级器在候选程序版本检查时报 `permission denied`，需下载修复版平台包并运行安装脚本引导升级一次，保留配置与 hooks；此后使用修复后的升级器。

独立 updater 在另一项用户管理任务中运行，不属于 daemon 的生命周期。准备完成并确认 HTTP 响应后，停止原服务，备份并替换二进制，再按原服务定义启动。配置、hooks、认证文件和启动参数保留。30 秒内确认管理器的新 PID 和 `/healthz` 目标版本后才记录成功；失败时恢复旧二进制并验证原服务。升级不停止 agent，但会短暂中断监控，清空 daemon 的内存会话状态；有工作中的会话时仍允许确认升级。

升级记录保存在 `~/.agentmate/updates/state.json`，日志为该目录下的 `update.log`，最近一次旧二进制保存在 `previous`（Windows 为 `previous.exe`）。目录和记录使用私有权限/ACL，跨进程锁防止重复升级。任务完成并释放锁后清理临时文件和管理任务。daemon 启动及状态查询会识别中断事务；已经进入安装的事务使用保留的 updater 回退，未进入安装的事务标记失败。此持久化仅用于升级事务，不持久化会话。

若回退也失败，任务保留错误和旧二进制，需人工修复服务管理器或恢复备份。整个机器掉电后若服务无法启动，自动恢复也无法运行，需要先恢复可启动的二进制。设备或远程节点的协议兼容性需按发布说明处理，此功能不会替它们升级。

## 发布约定与验证

发布新版本时，在发布仓库 main 下新增 `service/v<语义化版本>/`，包含全部目标的 `agentmate-v<版本>-<系统>-<架构>.tar.gz`（Windows 为 `.zip`）、`SHA256SUMS` 和 `README.md`。按源码仓库 `release/build.sh` 构建，使用单次提交发布完整版本目录；更新器不依赖顶层 README 或 Gitea Releases。保留旧版本目录。

本地运行 `go test ./internal/update ./internal/httpapi`，再运行 `go test ./...`。macOS 长临时目录可能超过 Unix socket 长度限制，可使用 `TMPDIR=/tmp`。

可选验证：

- `AGENTMATE_UPDATE_LIVE=1 go test ./internal/update -run TestLivePublicReleaseRepository -count=1 -v`：读取公开仓库并下载当前平台包验证 SHA256，不安装。
- macOS：`AGENTMATE_UPDATE_INTEGRATION=1 go test ./internal/update -run 'TestDarwin(ManagedUpgradeAndRollback|IndependentUpdater)' -count=1`：创建临时独立 LaunchAgent 验证正常升级、启动失败回退与 updater 独立生命周期，不修改正式服务。
- Windows 在已安装并运行官方登录任务的普通用户 PowerShell 中执行以下只读检查。测试通过真实的 ScheduledTasks 和 CIM 连续核验两次 PID 与路径，记录耗时。脚本写入测试临时目录，不修改已安装程序或计划任务。

```powershell
$env:AGENTMATE_UPDATE_WINDOWS_LIVE = '1'
go test ./internal/update -run '^TestWindowsManagedTaskLive$' -count=1 -v
```

Linux 和 Windows 的管理器命令、任务生成、权限与文件替换需在对应系统运行测试和实际用户服务验收；交叉编译不替代这些验收。
