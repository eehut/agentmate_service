# AgentMate 发布包

运行 `./release/build.sh`，在 `release/dist/` 生成三个平台、每个平台两种架构的发布包。默认版本读取 `internal/version.Version`，也可使用 `./release/build.sh 1.2.3` 覆盖发布版本，不修改源码。

| 系统 | 架构 | 包名格式 | 安装说明 | 安装模式 |
| --- | --- | --- | --- | --- |
| macOS | arm64（Apple Silicon）、amd64（Intel） | `agentmate-v<版本>-darwin-<架构>.tar.gz` | [macOS](INSTALL-macOS.md) | daemon 或 proxy |
| Linux | amd64（x86_64）、arm64（aarch64） | `agentmate-v<版本>-linux-<架构>.tar.gz` | [Linux](INSTALL-linux.md) | daemon 或 proxy |
| Windows | amd64（x64）、arm64（ARM64） | `agentmate-v<版本>-windows-<架构>.zip` | [Windows](INSTALL-windows.md) | **仅 proxy（代理模式）** |

**Windows 只支持安装为代理模式。** 需要收集 Codex／Claude Code hooks 时，请在 WSL、macOS 或 Linux 安装 daemon，再用 Windows 代理连接。

每份发布包包含可执行文件、对应安装脚本、该平台的 `README.md`、`BUILDINFO.txt` 和 `docs/proxy_mode.md`。解压后无需安装 Go 即可运行。生成的压缩包和校验文件仅保存在本地，不纳入 Git。

## 构建

完整发布构建需要 macOS、符合 `go.mod` 要求的 Go、Xcode Command Line Tools、`tar`、`zip`，以及 `shasum` 或 `sha256sum`。macOS 的两个架构均启用 cgo，以保留 CH340 USB 串口自动发现；Linux 和 Windows 使用无 cgo 构建。

```sh
go test ./...
./release/build.sh
```

可以用 `TARGETS` 只构建指定目标；例如在 Linux 上构建 Linux 与 Windows 发布包：

```sh
TARGETS="linux/amd64 linux/arm64 windows/amd64 windows/arm64" ./release/build.sh
```

`SHA256SUMS` 记录本次构建产物的校验值。旧版本或未选中的目标包会保留在 `dist/`，不包含在本次校验清单中。

## 校验与解压

macOS／Linux 在 `release/dist/` 中校验，并将下面的包名替换为实际下载的文件名：

```sh
shasum -a 256 -c SHA256SUMS
# Linux 也可以使用：sha256sum -c SHA256SUMS
tar -xzf 'agentmate-v<版本>-<系统>-<架构>.tar.gz'
```

Windows 可在 PowerShell 使用 `Get-FileHash '.\agentmate-v<版本>-windows-<架构>.zip' -Algorithm SHA256`，将结果与 `SHA256SUMS` 中对应行比较，再用资源管理器或 `Expand-Archive` 解压。

进入解压后的目录，按包内 `README.md` 安装。交叉编译与自动测试不能替代各平台的真实 USB 设备和用户登录自启动验收。
