# macOS 安装

```sh
./install.sh
./install.sh --skip-hooks
./install.sh --providers codex,claude --replace-hooks
```

默认使用脚本旁的二进制，以普通用户运行，无需 sudo。安装至 ~/.agentmate/bin，默认检测并配置 Codex/Claude hooks，可选择跳过。重复安装保留配置和凭据，备份旧文件并重启统一服务。

面板 http://127.0.0.1:8765/，本地 hooks 使用私有 Unix socket；来源列表默认为空，可在面板添加多个远程来源。设备由当前节点发现和管理。

自启动使用 LaunchAgent com.agentmate.daemon。自启动失败时保留程序和 hooks，可手动运行 ~/.agentmate/bin/agentmate daemon；服务管理器可用后执行 configure-service。WSL 无可用 systemd 时采用同一手动运行方式。升级必须同时更新来源节点和固件。

烧录设备固件前，在 Web 面板的设备卡片点击“安全移除”，等待显示“已移除，可烧录”后使用烧录工具。daemon 会释放串口并暂停重连，其他设备与会话监控继续运行。烧录完成并关闭工具占用的串口后，点击“重新连接”，或拔出再插入恢复连接。拔插检测每三秒进行一次，短暂拔插未被识别时可用按钮恢复；daemon 重启后恢复自动连接。

详见 [统一节点](docs/unified_nodes.md)。
