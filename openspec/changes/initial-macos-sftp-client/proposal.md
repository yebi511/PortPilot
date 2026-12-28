# 初始 macOS SFTP 客户端提案

## Why

PortPilot 将为 macOS 用户提供一款开源的 SFTP 桌面文件管理工具，支持可靠地在 Mac 与远程服务器之间传输文件，包括通过 SSH 跳板机才能访问的内网服务器。首个版本建立适合开发与系统管理日常使用的文件浏览、连接管理和传输基础能力。

## What Changes

- 提供符合 macOS 操作习惯的 Finder 风格双栏文件浏览界面，左侧为本地文件，右侧为远程文件，并支持独立连接的多个远程服务器标签页。
- 支持文件与目录导航、多选、排序、拖拽、新建、重命名、删除以及远程权限修改。
- 支持保存和管理服务器信息、导入 OpenSSH 配置，通过 macOS Keychain 安全保存凭据。
- 支持密码、SSH 私钥（含带口令保护的私钥）、SSH Agent 认证、主机密钥验证，以及单级或多级有序 SSH 跳板机连接。
- 提供全局传输队列，支持文件和目录递归上传下载、并行传输、进度、速率、预计剩余时间、取消、重试与文件冲突处理。
- 通过持久化传输任务、自动重连和安全断点续传，处理暂时断网、SSH 连接中断、系统休眠唤醒及应用重启。
- 提供独立的 macOS `.app` 应用及 `.dmg` 安装包，包含运行所需的应用程序和前端资源。

## Capabilities

### New Capabilities

- `server-profiles`: 服务器配置保存、OpenSSH 配置导入、跳板机配置与安全凭据引用。
- `ssh-connectivity`: SSH 认证、主机身份验证、直连与多级跳板机 SFTP 会话及连接生命周期管理。
- `file-browser`: Finder 风格双栏导航、独立远程标签页、本地与远程文件管理及发起传输的原生交互。
- `file-transfers`: 并行上传下载调度、递归目录传输、进度展示、冲突处理、取消与手动重试。
- `transfer-recovery`: 传输状态持久化、暂时性故障处理、重连、重启恢复与安全断点续传。

### Modified Capabilities

## Impact

- 建立 macOS 应用及领域、界面、SSH/SFTP、文件系统、凭据与持久化组件。
- 使用 Go、Wails v3、Vue 3、TypeScript 和 Vite 构建 macOS 桌面应用，基于 `golang.org/x/crypto/ssh` 和 `github.com/pkg/sftp` 实现 SSH/SFTP 连接，以 SQLite 持久化应用数据，并使用 Go Modules 与前端包管理器管理依赖。
- 涉及本地文件系统、出站 SSH 连接以及用户授权的 SSH 配置和密钥访问。长期保存的敏感凭据使用 macOS Keychain。
- 将使用 OpenSSH 服务器验证协议兼容性和故障恢复能力，覆盖受限网络环境与多级跳板机链路。
