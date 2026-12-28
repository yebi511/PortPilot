# PortPilot 首版验收记录

## 验收环境

- macOS（Apple silicon）、Go、Wails v3.1.0、Vue 3、TypeScript。
- 使用项目内 Docker Compose 隔离的 OpenSSH 测试服务器、独立测试数据库及测试密钥。
- 所有传输内容均为本项目生成的测试数据。

## 服务器配置、SSH 与文件浏览（8.1）

| 规范 | 验证结果 |
| --- | --- |
| `server-profiles` | 新建、修改、删除、配置重启读取、认证配置及 Keychain 测试通过。真实安装版中导入测试 SSH Config，保存 5 台服务器和 4 条有序跳板引用，导入预览明确提示不支持的字段。 |
| `ssh-connectivity` | 密码、普通私钥、带口令私钥、Agent 认证通过。安装版直连、单级跳板与双级跳板同时建立独立标签页，各级 RSA 主机指纹与测试容器指纹一致。双级跳板目标真实下载 `server.txt`，内容为 `target`。 |
| `file-browser` | 本地和远程目录导航、独立标签页、排序、多选、新建、重命名、删除及权限操作通过。延迟目录响应与标签页切换测试通过，切换至直连标签时双级跳板下载仍正常完成。 |

相关测试包括 `TestProfileSurvivesDatabaseReopening`、`TestImportUpdatesAndResolvesJumpAliasesAtomically`、`TestConnectorAuthentication`、`TestConnectorJumpRoutes`、`TestHostTrustLifecycle`、`TestConnectionPool`、`TestSFTPBrowser`、`TestRemoteFileOperations`、`TestSlowServerDoesNotBlockOtherBrowsers` 及前端浏览状态测试。

## 文件传输（8.2）

- 多服务器和同服务器并行调度、全局并发限制动态调整、单服务器 SSH 连接容量与共享会话通过测试。
- 真实窗口并行上传两个 512 MiB 文件及包含 128 MiB 文件的目录，显示独立进度及速度。界面重载可还原队列快照。
- 双栏两文件多选拖拽通过，先上传至指定远程子目录，再下载至指定本地子目录，逐文件比对内容一致。
- 安全覆盖、保留两者、目录合并、递归扫描、取消、重试、异常及大小未知时的进度处理通过测试。
- 队列恢复时需要新凭据的任务进入等待认证状态，真实窗口输入测试密码后下载完成。数据库凭据引用保持为空。
- 在设置窗口修改全局并行文件数为 2，指定服务器 SSH 连接上限为 1，SQLite 读回结果一致。实际连接池测试确认提高上限可以使用新容量，降低上限期间已有活动会话仍可继续操作。
- Finder 原生拖入目标解析、上传队列、精确文件承诺目标路径、文件与目录内容、取消和失败返回错误均已通过服务集成测试 `TestFinderTransferService`。
- 正式版已通过 Finder 单文件拖入当前远程目录，以及多选文件与目录拖入指定远程子目录的实测（7.4）。5 个队列条目全部完成，三个文件的 SHA-256 与本地源一致，空目录完整保留。
- 正式版已通过 Finder 多选文件及目录拖出实测（7.5）。4 个下载队列条目全部完成，实际目标为 Finder 的 `outbound` 目录，两个文件的内容及完整目录结构均与上传源一致。
- 正式版实际取消原生拖放手势后，队列记录数保持不变。再次拖出已移离原路径的测试文件，Finder 显示失败，队列准确记录源文件不存在，目标目录没有该失败文件。服务集成测试亦确认已接受但尚未完成的文件承诺在取消任务后返回错误，且无最终文件产生。
- 复验 `TestFinderTransferService`、`TestSafeFileCommit`、`TestRecursiveDirectoryTransfer`、`TestTransferSchedulerCapacity`、`TestTransferSchedulerSameTarget`、`TestCancelAndRetryTransfers`、`TestConflictDecisions`、`TestInvalidResumeAndNewConflict`、`TestProgressViews`、`TestDirectoryRescanKeepsCompletedChildren`、`TestTransferAuthenticationRetry` 与 `TestStreamRoundTrip`，十二项均通过 Go 竞态检测及隔离 SSH 集成测试。结合上述正式界面和内容比对，8.2 验收通过。

### Finder 人工验收

已使用从通用应用包复制的正式版、隔离测试库与真实 Finder 窗口完成验收。测试服务器为 `direct`，远程验收目录为 `/home/portpilot/files/portpilot-finder-acceptance`，其中 `target` 为指定目标子目录。

1. 在 Finder 的 `.build/finder-acceptance/inbound` 目录将 `finder-single.txt` 拖入远程栏空白处，再多选 `finder-input.txt` 与 `finder-input-folder` 拖到 `target` 文件夹行上，验证实际目标路径与文件内容。
2. 进入远程 `target` 目录，多选文件与目录，点击工具栏「拖到 Finder」，按住「拖动此处」拖入 Finder 的 `.build/finder-acceptance/outbound`，以 SHA-256 和递归目录比对验证结果。
3. 对专用测试文件 `finder-failure.txt` 验证取消手势及源文件不存在时的失败反馈。从成功完成的 9 个队列记录开始，取消手势不新增任务，后一次失败拖出产生第 10 个记录，状态为失败并保留明确原因。

上述三个步骤均已完成实际操作及结果核对。

## 故障恢复（8.3）

| 场景 | 验证结果 |
| --- | --- |
| 双向大文件续传 | `TestBidirectionalNetworkResume` 通过。512 MiB 文件上传和下载分别在传输过程中停止目标容器，恢复后保留原部分文件及安全检查点，最终 SHA-256 一致。 |
| 多级链路中断 | `TestSchedulerRebuildsBrokenJumpRoute`、`TestJumpHostDisconnectAndReconnect` 通过。按配置顺序重建受影响链路，独立服务器任务继续运行。 |
| 网络路径、超时与重试 | 网络路径监测、SSH 保活、等待网络、超时重试及认证错误分类测试通过。 |
| 休眠唤醒 | macOS 原生 NSWorkspace 通知回调和模拟休眠唤醒后的失效 SSH 链路重建通过测试。未主动让本机进入系统休眠。 |
| 正常退出和异常终止 | `TestTransferRestartRecovery` 的正常退出及独立子进程异常终止两种场景通过，未完成文件续传并校验内容。 |
| 完成提交与递归恢复 | 已提交目标的识别、目标不确定时等待用户处理、源及部分内容校验、目录重扫保留已完成子任务测试通过。 |

另已完成 4,295,032,835 字节文件的实际双向传输测试，上传和下载后 SHA-256 内容一致。

## 构建与安装（8.4）

- `go test -race -v -count=1 -timeout 220s ./...` 完整回归通过，包含隔离 SSH 环境及测试 Keychain。73 个顶层测试通过，辅助进程测试作为顶层测试被跳过，但在异常退出父测试中实际运行。
- `node --test frontend/tests/browser.test.mjs` 的 3 项测试通过，Vue 类型检查与 Vite 生产构建通过。
- `wails3 task darwin:package:universal` 生成 arm64 和 x86_64 双架构应用，最低支持 macOS 14，临时签名通过严格校验。
- `bin/PortPilot.dmg` 通过磁盘映像校验、只读挂载、复制到独立 Applications 测试目录和签名验证。在当前 Apple silicon Mac 使用系统 PATH 启动安装后的应用，成功从双级跳板目标下载文件。动态依赖仅为 macOS 系统框架及系统库，应用包含前端和 Go 协议实现。
- Intel 架构已构建并通过签名与架构检查，实际运行限于当前 Apple silicon Mac。
- 配置、Keychain 凭据、已有完整文件和可恢复部分文件保护相关集成测试均通过。

安装包为开发阶段临时签名版本。
