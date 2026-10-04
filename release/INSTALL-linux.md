# Linux 安装说明

选择 `linux-amd64`（x86_64）或 `linux-arm64`（aarch64）发布包，可用 `uname -m` 查看架构。解压后，在终端进入包含 `agentmate` 与 `install.sh` 的目录。发布包无 cgo 依赖，不需要安装 Go。

## 安装 daemon

以普通用户运行，无需 `sudo`。登录自启动需要可连接的 systemd 用户服务。需要配置 hooks 的 `codex`／`claude` 应已安装并在当前 PATH 中可用。

```sh
./agentmate version
./install.sh
```

程序安装至 `~/.agentmate/bin/agentmate`，合并检测到的 provider hooks，并启用、立即启动 `agentmate.service` 用户服务。被修改的配置会先备份，其他设置会保留。仅在确实需要替换整个 hooks 配置时使用 `./install.sh --replace-hooks`。

打开 `http://127.0.0.1:8765/` 查看会话和设备；Codex 如有提示，请用 `/hooks` 检查并信任新增 hooks。Linux 自动发现 CH340 的 `/dev/ttyUSB*` 端口；串口访问权限取决于发行版，普通用户应具有对应串口设备的读写权限（通常由 `dialout` 或 `uucp` 组控制）。

## 安装代理

设备接在本机、会话在其他服务器时，使用代理模式；此模式不配置 hooks。

```sh
./install.sh --mode proxy
```

打开 `http://127.0.0.1:8767/`，添加服务端地址（例如 `https://服务器地址:8766`），填入从服务端本机面板 `http://127.0.0.1:8765/` 取得的访问令牌和证书指纹。详见发布包内的 `docs/proxy_mode.md`。

daemon 与 proxy 使用独立自启动项。如同机运行两者，应关闭 daemon 本地设备发现或为两者指定不同串口，避免争用设备。

## 状态与日志

```sh
systemctl --user status agentmate.service
systemctl --user restart agentmate.service
journalctl --user -u agentmate.service -f
# 代理模式将 agentmate.service 替换为 agentmate-proxy.service
```

自启动在用户登录后运行，不安装系统级服务、不启用 linger。若 systemd 用户服务不可用（如某些容器或 WSL 环境），安装脚本会保留二进制和已配置的 hooks，并提示自启动未完成。可手动运行 `~/.agentmate/bin/agentmate daemon` 或 `~/.agentmate/bin/agentmate proxy`，停止手动进程后再运行 `~/.agentmate/bin/agentmate configure-service --mode daemon`（代理用 `--mode proxy`）重试。

在 WSL 中作为 Windows 代理的服务端时，可手动运行 `~/.agentmate/bin/agentmate daemon -devices-enabled=false`，由 Windows 代理直接访问 USB 设备。详见包内代理模式说明。

如需在终端直接使用 `agentmate`，将 `export PATH="$HOME/.agentmate/bin:$PATH"` 加入 shell 启动文件。升级时解压新包并重新执行相同模式的安装命令，服务将重启；daemon 的内存会话状态会清空。
