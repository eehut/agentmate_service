# linux 安装

```sh
./install.sh
./install.sh --skip-hooks
./install.sh --providers codex,claude --replace-hooks
```

默认使用脚本旁的二进制，以普通用户运行，无需 sudo。安装至 ~/.agentmate/bin，默认检测并配置 Codex/Claude hooks，可选择跳过。重复安装保留配置和凭据，备份旧文件并重启统一服务。

面板 http://127.0.0.1:8765/，本地 hooks 使用私有 Unix socket；来源列表默认为空，可在面板添加多个远程来源。设备由当前节点发现和管理。

自启动使用 用户级 systemd agentmate.service。自启动失败时保留程序和 hooks，可手动运行 ~/.agentmate/bin/agentmate daemon；服务管理器可用后执行 configure-service。WSL 无可用 systemd 时采用同一手动运行方式。升级必须同时更新来源节点和固件。

使用支持 BLE 的 AgentMate 设备时，需要开启蓝牙适配器、运行 BlueZ，并允许当前用户通过系统 D-Bus 访问蓝牙。在本机面板“设备 → 蓝牙设备连接”中搜索设备，输入设备屏幕上的 6 位验证码完成绑定。串口连接优先，固件升级需使用串口。

烧录设备固件前，在 Web 面板的设备卡片点击“安全移除”，等待显示“已移除，可烧录”后使用烧录工具。daemon 会释放串口并暂停重连，其他设备与会话监控继续运行。烧录完成并关闭工具占用的串口后，点击“重新连接”，或拔出再插入恢复连接。拔插检测每三秒进行一次，短暂拔插未被识别时可用按钮恢复；daemon 重启后恢复自动连接。

详见 [统一节点](docs/unified_nodes.md)。
