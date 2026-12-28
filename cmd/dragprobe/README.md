# Finder 文件承诺验证原型

此独立测试程序验证 Wails macOS 原生拖入事件与 AppKit 文件承诺的集成方式，应用通过 `NativeWindow()` 获取自身的原生窗口句柄，`internal/macos/filepromise` 在主线程创建拖拽会话，并通过 `NSOperationQueue` 在线程独立的回调中向 Go 请求实际文件内容。

## 验证方式与结果

- 从 Finder 将本地测试文件拖入 `Drop a local file here` 区域。实测 Wails `WindowFilesDropped` 事件返回了该文件的实际路径，Go 将结果传递至 WebView。
- 点击 `Arm file` 后，将承诺文件区域拖到 Finder 的测试目录。实测原型进入 `accepted` 状态，Finder 收到文件，Go 异步写入的 49 字节内容与预期完全一致。
- 将承诺文件拖到不能接收的区域并放开鼠标。实测原生回调进入 `canceled` 状态，无下载回调被调用。

实际业务界面应在用户选中远程文件并开始拖动时，准备相应的文件承诺及源文件标识。每个承诺绑定一个 Go 传输任务，Finder 提供的目标路径作为该任务的目标，完成后才通知原生完成回调。传输内容仍由 Go 文件传输队列负责。

目录拖出选择 `public.directory` 类型，Go 回调在 Finder 提供的目标位置创建目录并等待递归传输结果。原型中的 `Arm folder` 提供该分支的示例。失败时通过完成回调返回错误，原型中的 `Arm failure` 提供示例。第 7.5 项在正式界面中完成多选、目录传输、下载进度及失败场景的完整验证。
