# Windows 安装说明（仅代理模式）

**Windows 只支持安装为 proxy（代理模式），不支持安装 daemon 或配置本机 Codex／Claude Code hooks。** 请在 WSL、macOS 或 Linux 安装 daemon 收集会话，由 Windows 代理连接该服务端并管理本机 USB／COM 设备。

选择 `windows-amd64`（x64）或 `windows-arm64`（ARM64）发布包，可在“设置 → 系统 → 关于 → 系统类型”查看架构。解压 ZIP 后，在 PowerShell 进入包含 `agentmate.exe` 与 `install.ps1` 的目录，无需安装 Go。

## 安装代理

以当前普通用户运行：

```powershell
.\agentmate.exe version
.\install.ps1
```

若 PowerShell 执行策略阻止运行脚本，可仅为此次安装进程指定策略：

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install.ps1
```

程序安装至 `%USERPROFILE%\.agentmate\bin\agentmate.exe`，并创建当前用户登录触发的计划任务 `AgentMate Proxy-<用户 SID>`，立即启动代理。无需保存登录密码，不安装系统级服务，也不配置 hooks。重装时会停止旧任务并备份已有程序／任务配置。

## 连接 WSL 或局域网服务端

1. 在 WSL、macOS 或 Linux 安装并运行 daemon。
2. 从服务端本机面板 `http://127.0.0.1:8765/` 的“查看代理接入信息”复制访问令牌和证书 SHA-256 指纹。
3. 打开 Windows 代理面板 `http://127.0.0.1:8767/`，添加服务端，填入 HTTPS 地址、令牌和指纹。WSL 通常填写 `https://127.0.0.1:8766`；局域网服务器填写 `https://服务器地址:8766`。
4. 保存后自动连接，只有一个服务端时自动选中。将设备连接至 Windows USB，代理会发现 CH340 COM 口，无需把 USB 绑定到 WSL。

若 WSL localhost 转发不可用，请使用 Windows 可达的 WSL 地址，并确认 HTTPS 端口可达。详见发布包内的 `docs/proxy_mode.md`。

## 状态、日志与手动运行

```powershell
Get-ScheduledTask -TaskName 'AgentMate Proxy-*'
Get-Content "$env:USERPROFILE\.agentmate\logs\proxy.log" -Tail 50 -Wait
```

如果安装输出提示自启动失败，可在停止已有代理实例后手动运行：

```powershell
& "$env:USERPROFILE\.agentmate\bin\agentmate.exe" proxy
# 自动发现失败时，可指定实际端口：
& "$env:USERPROFILE\.agentmate\bin\agentmate.exe" proxy -device-ports COM3
```

停止手动运行的代理后，可重试自启动配置：

```powershell
& "$env:USERPROFILE\.agentmate\bin\agentmate.exe" configure-service --mode proxy
```

升级时解压新包并重新运行 `.\install.ps1`。不要直接双击 `agentmate.exe` 启动代理；手动运行时必须明确传入 `proxy` 子命令。
