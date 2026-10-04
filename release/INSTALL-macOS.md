# macOS 安装说明

选择 `darwin-arm64`（Apple Silicon）或 `darwin-amd64`（Intel）发布包。可用 `uname -m` 查看架构：`arm64` 对应 Apple Silicon，`x86_64` 对应 Intel。解压后，在终端进入包含 `agentmate` 与 `install.sh` 的目录。

## 安装 daemon

以普通用户在图形登录会话中运行，无需 `sudo`。需要配置 hooks 的 `codex`／`claude` 应已安装并在当前终端的 PATH 中可用。

```sh
./agentmate version
./install.sh
```

程序安装至 `~/.agentmate/bin/agentmate`，合并检测到的 provider hooks，并配置 LaunchAgent 登录自启动、立即启动 daemon。被修改的配置会先备份，其他设置会保留。仅在确实需要替换整个 hooks 配置时使用 `./install.sh --replace-hooks`。

打开 `http://127.0.0.1:8765/` 查看会话和设备；Codex 如有提示，请用 `/hooks` 检查并信任新增 hooks。本发布包启用 cgo，支持 CH340 USB 串口自动发现。

## 安装代理

设备接在本机、会话在 WSL 或其他服务器时，使用代理模式；此模式不配置 hooks。

```sh
./install.sh --mode proxy
```

打开 `http://127.0.0.1:8767/`，添加服务端地址（例如 `https://服务器地址:8766`），填入从服务端本机面板 `http://127.0.0.1:8765/` 取得的访问令牌和证书指纹。详见发布包内的 `docs/proxy_mode.md`。

daemon 与 proxy 使用独立自启动项。如同机运行两者，应关闭 daemon 本地设备发现或为两者指定不同串口，避免争用设备。

## 状态与日志

```sh
# daemon；代理模式将 com.agentmate.daemon 替换为 com.agentmate.proxy
launchctl print "gui/$(id -u)/com.agentmate.daemon"
launchctl kickstart -k "gui/$(id -u)/com.agentmate.daemon"
tail -f "$HOME/.agentmate/logs/daemon.log" "$HOME/.agentmate/logs/daemon.err.log"
# 代理日志：~/.agentmate/logs/proxy.log 和 proxy.err.log
```

若自启动失败，按安装输出查看诊断；可先手动运行 `~/.agentmate/bin/agentmate daemon` 或 `~/.agentmate/bin/agentmate proxy`，停止手动进程后再运行 `~/.agentmate/bin/agentmate configure-service --mode daemon`（代理用 `--mode proxy`）重试。SSH 安装时可能需要在图形登录后重试。

如需在终端直接使用 `agentmate`，将 `export PATH="$HOME/.agentmate/bin:$PATH"` 加入 shell 启动文件。升级时解压新包并重新执行相同模式的安装命令，服务将重启；daemon 的内存会话状态会清空。
