# PortPilot

PortPilot 是一款开源的 macOS SFTP 客户端，支持在 Mac 和多台服务器之间拖放文件、并行传输。

- **多级跳板机**：导入 `ProxyJump` 配置，或在界面中直接调整跳板机顺序。
- **断点续传**：断网或重启后恢复传输队列，续传前逐字节核对已传内容。

[**下载 PortPilot.dmg**](https://github.com/yebi511/PortPilot/releases/latest/download/PortPilot.dmg) · macOS 14 或更新版本 · Apple silicon 和 Intel Mac

打开 DMG，将 PortPilot 拖入「应用程序」文件夹。当前版本使用临时签名，尚未经过 Apple 公证。[查看发布说明](https://github.com/yebi511/PortPilot/releases/latest)

![PortPilot 主界面，展示本地和远程文件、服务器标签页及并行传输队列（示例数据）](docs/images/portpilot.png)

## 开发环境

- macOS 14 或更新版本
- Go 1.26 或更新版本
- Node.js 与 pnpm 11.25.0
- Xcode Command Line Tools
- Wails CLI v3.1.0

```sh
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
wails3 build
wails3 package GOOS=darwin
```

macOS 应用包生成在 `bin/PortPilot.app`。

## macOS 打包

```sh
wails3 task darwin:package:dmg
wails3 task darwin:package:universal:dmg
```

第一条命令生成当前 Mac 架构的 `bin/PortPilot.app` 和 `bin/PortPilot.dmg`，第二条命令构建 Apple silicon 与 Intel 通用安装包。DMG 中包含应用和 `Applications` 目录链接。

开发阶段的应用使用本地临时签名。已在 macOS 实测 DMG 校验、只读挂载、从磁盘映像复制应用、验证签名及启动复制后的独立应用。公开发布时可配置 Developer ID 签名与 Apple 公证。

## 主要依赖

| 依赖 | 固定版本 | 许可证 |
| --- | --- | --- |
| Wails / Wails Runtime | 3.1.0 | MIT |
| Vue | 3.5.48 | MIT |
| Vite | 8.4.4 | MIT |
| @vitejs/plugin-vue | 6.1.2 | MIT |
| TypeScript | 5.9.3 | Apache-2.0 |
| vue-tsc | 3.4.4 | MIT |
| golang.org/x/crypto | 0.57.0 | BSD-3-Clause |
| github.com/pkg/sftp | 1.13.13 | BSD-2-Clause |
| modernc.org/sqlite | 1.64.0 | BSD-3-Clause |

依赖的精确版本由 `go.mod`、`go.sum` 与 `frontend/pnpm-lock.yaml` 锁定。应用发行包需要随实际分发的依赖附带其许可证文本。

## SSH 配置导入

导入 OpenSSH 配置时支持 `Host`、`HostName`、`User`、`Port`、`IdentityFile` 和 `ProxyJump`，包括匹配的通配主机默认配置、有序跳板机链路及显式的跳板用户名和端口。导入前提供配置预览及已有服务器名称冲突处理。

无法解析的跳板机引用、额外的私钥配置以及 `Include`、`Match`、`ProxyCommand` 等暂未实现的指令会在预览中提示。导入只读取用户选择的配置文件，动态代理命令不会被执行。

## 使用方式

- 打开 PortPilot，点击「服务器」创建或导入 SSH 配置，可按顺序选择跳板机。
- 右栏打开一个或多个远程标签页，左栏浏览本机目录。选中文件或目录后可点击上传、下载，或直接拖动到对侧目录。
- 上传或下载遇到同名文件或文件夹时，会自动弹出冲突处理对话框。勾选「对本次传输中所有适用的冲突使用此规则」后，所选操作也会用于本批次随后发现的冲突，包括文件夹内的项目。
- 展开「传输队列」查看每项任务的进度与速度，处理暂缓的冲突、取消、认证和重试。
- 点击「设置」调整全局并行传输数量及单服务器 SSH 连接上限。
- 从 Finder 拖入远程文件列表可上传。拖出时选中远程项目，点击「拖到 Finder」，再按住「拖动此处」按钮拖至 Finder 中的目标文件夹。

完整首版验收情况见 [验收记录](openspec/changes/initial-macos-sftp-client/verification.md)。
