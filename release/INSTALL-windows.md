# Windows 安装

解压后执行：

```powershell
.\install.cmd
# 只收集远程来源，不安装本机 hooks：
.\install.cmd -SkipHooks
# 指定 provider；替换已有 hooks 需显式指定：
.\install.cmd -Providers codex,claude -ReplaceHooks
```

`install.cmd` 自动以 `-ExecutionPolicy Bypass` 启动仅用于本次安装的 PowerShell 进程，无需先执行 `Set-ExecutionPolicy`，不修改用户或系统的执行策略。已有参数继续传给 `install.ps1`；也可以直接运行 `powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\install.ps1`。

以当前普通用户安装至 ~/.agentmate/bin，配置登录计划任务 AgentMate-<用户 SID>，默认检测 Codex/Claude 并配置 hooks。面板 http://127.0.0.1:8765/，Windows hooks 独立监听回环端口 8768，COM 口设备自动发现。WSL 和远程服务器安装同一服务，在 Windows 面板添加来源并分别启用。

自启动未完成时，可以运行已安装的 agentmate.exe daemon；随后执行 configure-service 重试。仅用户登录时自启动，不安装系统服务。升级必须同时更新来源节点和固件。Windows hooks、真实设备及登录任务需实机验证。

使用支持 BLE 的 AgentMate 设备时，需要 Windows 10 版本 1709 及以上或 Windows 11，请在系统设置中开启蓝牙。在本机面板“设备 → 蓝牙设备连接”中搜索设备，输入设备屏幕上的 6 位验证码完成绑定。串口连接优先，固件升级需使用串口。

烧录设备固件前，在 Web 面板的设备卡片点击“安全移除”，等待显示“已移除，可烧录”后使用烧录工具。daemon 会释放串口并暂停重连，其他设备与会话监控继续运行。烧录完成并关闭工具占用的串口后，点击“重新连接”，或拔出再插入恢复连接。拔插检测每三秒进行一次，短暂拔插未被识别时可用按钮恢复；daemon 重启后恢复自动连接。

详见 [统一节点](docs/unified_nodes.md)。
