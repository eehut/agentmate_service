# AgentMate 开发指南

## 项目概述

AgentMate 是一个本地 Go 守护进程，收集 Codex 与 Claude Code 的生命周期 hook，在内存中维护会话状态，并通过 HTTP、Unix socket 和内嵌面板对外暴露。

## 仓库结构

- `cmd/agentmate`：CLI 入口与守护进程生命周期。
- `internal/adapter`：Provider 抽象与注册表。新增 provider 应在此扩展，而不是在代码库中到处分支。
- `internal/service`：会话状态机与快照。
- `internal/device`：串口设备发现、配对与会话投影。
- `internal/hook`：hook 与 Claude status-line 客户端。
- `internal/httpapi`：HTTP API 与内嵌面板。
- `internal/install`：hook 配置、合并、替换与备份。
- `internal/ipc`：Unix socket 设置。
- `internal/process`：平台相关的进程发现。
- `internal/codexusage`：Codex 配额与上下文窗口集成。
- `internal/plainlog`：面向人类阅读的 slog handler。
- `internal/version`：构建时服务版本。

## 开发命令

- 格式化已修改的 Go 文件：`gofmt -w <files>`。
- 先运行受影响包的测试，再执行完整测试：`go test ./...`。
- 构建：`./build.sh` 或 `go build -buildvcs=false -o agentmate ./cmd/agentmate`。
- 运行：`./agentmate daemon`；查看版本：`./agentmate version`。
- 安装：`./install.sh`（默认使用脚本所在目录下的 `agentmate`）；仅在需要替换现有 hook 时使用 `-F` 或 `--replace-hooks`。

## 必须遵守的不变量

- Hook 执行不得向 stdout 写入，也不得干扰调用它的 agent。
- 对 hook 与 status-line 客户端，daemon 投递失败应视为非致命；诊断信息写到 stderr。
- Provider 相关行为应通过 `adapter.Adapter` 及其注册表路由。
- 会话状态变更应通过 `service.Manager`；保留 turn 与 closed-turn 守卫，避免迟到的异步事件重新打开已结束的工作。
- HTTP/TCP 与 Unix socket 投递相互独立。修改 HTTP 监听地址不得静默改变 hook 使用的 socket。
- 会话状态有意仅保存在内存中；未经明确设计决策，不要添加持久化。
- 保持安全的配置行为：替换前备份文件、使用严格权限，且不要覆盖无关的用户设置。

## 日志约定

- Daemon 运行时使用 `log/slog` 与 `internal/plainlog`；消息必须使用英文。上下文用结构化 `key=value` 字段传递，不要依赖 `fmt.Sprintf` 拼进 message。
- 级别分工：
  - **Info**：用户可感知的生命周期，例如 session 创建与状态变化、设备发现、认证/配对流程、设备上下线与 degraded。
  - **Debug**：诊断细节，例如 hook/HTTP 明细、被守卫忽略的事件、探测退避、心跳失败计数、同步摘要、脱敏后的 AT 操作摘要。
  - **Warn**：可恢复故障，例如串口枚举失败、重复设备 ID、设置查询失败、设备告警投递失败。
  - **Error**：终止性故障，例如 daemon 因启动/运行错误退出。
- 暂不引入 Trace；不要记录 AT 通信原文，也不要记录配对码、设备密钥、server ID、nonce、proof、pair ID 或完整 `AT+SESSION`/`AT+EVENT` 参数。
- Hook 与 status-line 客户端不使用 slog；daemon 投递失败写 stderr。CLI/`install` 的用户提示不属于 daemon 运行时日志。

## Go 约定

- 使用 `log/slog` 与 `internal/plainlog`；运行时日志消息必须使用英文。
- 在调用方可能需要检查原因时，用 `fmt.Errorf("...: %w", err)` 包装错误。
- 平台相关实现放在 `_darwin.go`、`_linux.go` 等文件中，并为不支持的平台提供安全回退。
- 优先依赖注入与小接口，而不是包级全局测试钩子。
- 修改 adapter、状态转换、安装逻辑、传输处理、进程发现或设备管理时，应添加或更新测试。

## 版本与改动范围

- 遵循语义化版本。源码默认值在 `internal/version.Version`，发布构建可通过 `-ldflags -X` 覆盖。
- 不要在文档或与版本无关的包中硬编码当前发布号。
- 保持改动聚焦，避免无关清理，不要提交生成的二进制、本地状态或用户配置。
