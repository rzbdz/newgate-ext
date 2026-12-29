# Clients 与 Runtime

## 1. Agent descriptor

Agent descriptor 定义：

- 稳定 ID 和可执行文件候选；
- base URL、认证和模型槽位环境变量；
- 需要从子进程移除的冲突环境变量；
- 可选配置 takeover；
- 查找真实可执行文件的方法。

Agent 通过 ConfigHook capability 注册。Catalog 返回副本，consumer 不能修改
registry 内部对象。

## 2. Claude Code

Claude Code 使用 PATH shim。`newgate on claude` 在专用目录创建同名入口；
shim 找到真实 Claude 可执行文件，构造 Gateway URL 和 role 槽位环境变量，然后
exec 替换当前进程。

动态模式注入 role 名，让已经运行的会话在下一请求读取最新 profile。显式
`--profile` 则把本次调用钉在指定 profile。

### 2.1 会话内模型选择器（`modelPicker`）

Claude Code 的 `/model` 选择器默认只认识内置档位行（Default/Opus/Fable/Sonnet/
Haiku），不会发现第三方模型 id。启动器在每次启动时按**当时**的配置快照算出
`modelPicker` 行（profile 绑定 + provider `models` 声明，去重；与档位同名的模型
留给内置行；显式 `--profile` 时只列该 profile 的绑定），和 WebFetch 的
`skipWebFetchPreflight` 合并进同一段**位于 argv 最前**的 `--settings`，不改用户
任何文件，也不需要重启守护进程：下一次会话启动就会看到最新模型。选中一行时客户端
把该 `model` 字符串发回代理，由 `docs/04-configuration.md` §6 的名字解析落到
provider/model（精确、忽略大小写、缩写、`provider/model`、模糊匹配）。每行附带
来源说明（`provider · 档位 tier` 或 `provider · declared model`）。行按当前配置快照
生成：所有 profile 的绑定加上 provider `models` 声明（去重），`newgate fallback off`
时也一样——此时选中某行仍会路由到该模型自己的 profile（见 `docs/04-configuration.md`
§6 第 6 条）。

开关：`newgate plugin claudecode` 里的 `claudecode.model-picker`（出厂开）控制
选择器行，`claudecode.webfetch-preflight` 控制 WebFetch 跳过；两者独立，关掉一个
另一个仍留在同一段 `--settings` 里。launch 期的 `--settings` 通道由
`modules/claudecode/launchsettings.go` 统一管理：各功能只贡献自己的键。

若调用方自己已经传了 `--settings`（例如 Orca 的模型探测工具会传
`--settings '{"disableAllHooks":true}'`，Orca 的 GUI 会话也带自己的 settings）：当那份值
是**内联 JSON 对象**时，启动器把 `skipWebFetchPreflight` / `modelPicker` **合并**进那个
对象——调用方显式写的键优先，其余键原样保留；只有值不是内联 JSON（文件路径、无法解析）
时才保持调用方参数不动，并在 stderr 说明冲突、给出需要手加的键。

## 3. OpenCode

OpenCode 通过配置 takeover 注入 `newgate` provider，并重写选中的模型引用。
原文件保存在 backup 中；`newgate off opencode` 做逐字节恢复。

OMO 作为独立组件消费 OpenCode、Config、ConfigHook 和 CLI capabilities，注册
额外角色、takeover、诊断和命令。

## 4. Runtime

Runtime 拥有四类行为：

- daemon：spawn、stop、running、优雅交接；
- launch：解析真实程序、确保 proxy 存活、注入环境并 exec；
- injection：管理 PATH shim；
- takeover：按 Agent 机制执行 on/off/list。

CLI 通过 Runtime capability 使用 launch。仍存在的 package compatibility catalog
是迁移边界，不应成为新代码依赖。

## 5. 环境冲突

Shell 中已有 `ANTHROPIC_BASE_URL` 等变量可能覆盖配置文件。Shim 在子进程环境中
显式设置或删除相关变量，并在接管时给出可见警告。
