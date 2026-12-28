# OpenSSH 集成测试环境

使用 Docker Compose 在本机创建五台测试 SSH 服务器。真实业务服务器与用户的 SSH 配置均不参与测试。

```text
                            +---> single-target
                            |
Mac --> jump-a ------------+---> jump-b --> target
 |
 +----> direct
```

只有 `direct`、`jump-a` 在 Mac 的回环地址发布随机端口。其余主机通过内部容器网络访问，`target` 需要依次经过两台跳板机。

```sh
bash tests/ssh/fixture.sh up
bash tests/ssh/fixture.sh verify
bash tests/ssh/fixture.sh down
```

脚本在 `.build/ssh-fixture/` 中生成临时测试密钥、授权公钥和独立的 SSH 配置。`ssh_config` 支持 `direct`、`single-target`、`target` 三种访问路径。测试账户为 `portpilot`，密码为 `portpilot-fixture`，加密测试私钥的口令为 `portpilot-fixture-passphrase`。这些凭据只用于本机隔离测试环境。

`verify` 分别验证三个目标的主机标识、SFTP 目录浏览以及内网目标的访问路径限制。

## Go 协议兼容性测试

环境启动并通过 `verify` 后，运行：

```sh
PORTPILOT_SSH_FIXTURE="$PWD/.build/ssh-fixture" go test -v -count=1 ./tests/ssh
```

当前使用 OpenSSH 10.2p1、`golang.org/x/crypto` v0.57.0 和 `github.com/pkg/sftp` v1.13.13 完成实测。已验证密码认证、OpenSSH 格式的 Ed25519 私钥、加密 Ed25519 私钥、RSA 私钥、独立 SSH Agent 认证，以及 SFTP 子系统、目录读取和超过 4 GiB 的文件偏移读写。

测试使用 `verify` 生成的独立 `known_hosts` 文件验证服务器已信任的 Ed25519 主机身份，测试 Agent 使用单独的 Unix socket，避免影响用户的 SSH Agent。

`TestJumpRoutes` 使用 `internal/sshroute` 连接适配层建立单级及双级 SSH 链路，每一级采用独立认证配置，分别上传并下载约 8 MiB 的测试文件并核对内容一致性。`TestCancelJumpRouteHandshake` 验证最后一级握手等待用户确认时取消连接可以及时返回。`TestJumpHostDisconnectAndReconnect` 停止本测试环境的 `jump-b` 容器，确认下游请求报错，恢复容器后重新建立链路并验证目标服务器文件内容。上述场景已全部通过实测。
