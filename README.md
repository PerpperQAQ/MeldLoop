# MeldLoop

面向小团队的 AI 研发协作工作台。成员可以围绕同一个任务查看需求、分派工作、检查交付证据，并在授权范围内决定下一步操作。

MeldLoop 基于 [Tencent/LoopForge](https://github.com/Tencent/LoopForge/tree/a7c6f15cb8ff460a04e9800227e645af61d2e5d2) 独立开发。当前公开的是开发中的源码快照（源提交 `cb8f13e`）。仓库中的预约交付数据用于本地演示。

## 从哪里开始

| 想了解的内容 | 入口 |
| --- | --- |
| 项目、成员授权与任务接口 | [PM 服务](cmd/loopforge-pm) · [身份和接口约定](docs/loopforge-v2/lfp01-api.md) |
| Agent 如何选择工具、执行任务 | [工具路由](docs/loopforge-v2/lfp02-tool-router.md) · [执行边界](docs/loopforge-v2/lfp03-native-execution.md) |
| 预约交付演示与 macOS 客户端 | [桌面端源码](desktop/macos) · [构建脚本](desktop/macos/build.sh) |
| 上游平台的安装与使用 | [中文说明](README.zh-CN.md) · [English](README.upstream.md) |

上游安装步骤仅适用于基础平台。单独运行 PM 服务时，请使用独立数据库和监听地址，按[接口约定](docs/loopforge-v2/lfp01-api.md)配置身份验证。请勿把本地凭据、私钥或真实业务数据提交到仓库。

## 许可与致谢

保留上游 Tencent LoopForge 的版权声明和 MIT 许可。第三方组件遵循各自的许可条款，详见 [LICENSE](LICENSE) 和 [第三方声明](THIRD_PARTY_NOTICES.md)。
