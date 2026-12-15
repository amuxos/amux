<a id="cli-product-model"></a>

# CLI 产品模型

[English](cli-product-model.md) | [简体中文](cli-product-model.zh-CN.md)

主要命令组为 `setup`、`session`、`task`、`agent`、`schedule`、`memory`、`isolation`、`console` 和 `system`。

负责人私聊 `/amux` → Web 管理后台页负责开启、关闭系统级临时后台。缺省关闭，
开启后监听 `0.0.0.0:<console.port>`（当目标 origin 为 IPv6 字面地址时监听 `[::]:<console.port>`；默认端口 7892），30 分钟后自动关闭；重复开启不续期。
到期、手动关闭或 Hub 退出都会关闭监听并使所有浏览器会话失效，所有助手共用同一个管理器。
仅向已确认负责人的私聊卡显示服务器访问地址、剩余时间和每次新生成的 32 字符临时密码。
密码仅通过 stdin 传入子进程，不进入命令参数、URL、环境、日志或应用持久化；重新开启轮换密码。
每次开启时直接读取最新的 `console.port` 和 `console.public_url` 配置，修改配置无需重启 Hub。
`console.public_url` 可覆盖对外访问 origin；未配置时，若发行版注册了生效中的动态对外 origin 解析器，则在监听端口后解析实际浏览器入口，否则使用 Hub 主机 IP 和系统端口。
非回环 HTTP 可用于可信网络，但不加密；公网部署应使用 HTTPS。

`amux console` 保留为运维诊断命令，默认本机监听和 30 分钟寿命；非回环监听必须同时提供
`--password-stdin` 和非回环 `--public-url`（或由生效中的监听后 origin 解析器提供）。`--duration` 可以缩短但不能超过 30 分钟。
本机未提供密码时兼容五分钟有效的一次性 fragment 配对。临时密码换取 HttpOnly、
SameSite=Strict Cookie，会话有效期不会晚于后台关闭时间。退出登录只撤销当前浏览器会话，
不关闭后台。业务读取和事件流均需认证，写操作还要求精确 Host/Origin 和会话 CSRF token。
浏览器不将秘密写入 localStorage。Agent 和 enrollment actor 凭据不能启动此运维入口。
系统守护进程启动及维护重启/升级会剥离 Agent/Session 上下文环境变量（`AMUX_ACTOR_TOKEN`、`AMUX_ACTOR_TOKEN_FILE`、`AMUX_SESSION_ID`、`AMUX_TASK_ID`、`AMUX_PRINCIPAL_ID`），避免在会话内重启或升级时污染 Hub 进程。
托管子进程先核对直接父进程、已记录的 Hub PID 及同安装目录的 Hub 可执行文件，
再建立回环运维连接。宿主 HOME 遗留的 enrollment 文件不改变该托管子进程的身份；
显式 Agent/Session 身份仍拒绝启动，单独传入私有托管 flag 不授予权限。
这不表示已有多用户浏览器 RBAC。
托管后台管理宿主凭据库，不冒用 enrollment 所属 Principal。凭据值只写不读：操作人可以新建凭据配置，
设置或替换环境变量或凭据文件（执行 home 内的规范相对路径），删除单个条目，或在输入配置名后删除整个配置。
响应和列表只包含配置名、变量名和文件名，不返回凭据值或文件内容，也不写入浏览器草稿。
凭据目录中不是凭据配置的文件不会被覆盖或删除。

控制台包含总览、Session/Timeline、TaskRun/持久实例、Schedule、助手与群、专家内容/Pack、
凭据以及本地设置。不提供运行节点管理页、宿主 Shell 或任意命令接口。
后端能力列表决定可用操作；助手和群的设置修改复用 Hub 内正在运行的 Bridge 状态切换和版本检查，
包括确认和恢复选择。

点击列表中的会话可查看生命周期、运行目标等清单信息。若 Hub 拒绝访问会话，详情页会说明查看对话、队列以及操作会话所需的身份权限。

助手支持添加、停用、重新启用和删除。添加需要配置名、App ID 和 App Secret；服务端先向飞书校验后才保存，
并拒绝已存在的配置名或已被其他配置使用的应用。App Secret 不会返回。运行中的助手可为同一应用轮换
App Secret；使用其他应用需添加新助手。停用会保留凭据；只有已停用的助手可以删除，删除只移除其凭据，
群关联和设置保留。Bridge 随 Hub 启动，因此这些变更需执行 `amux system restart` 后生效；
列表会标出下次重启时启动或停止的助手，由运维人员决定何时重启 Hub。只有运行中的助手可以编辑实时设置。

关联群以飞书群名作为标题。Bridge 每次解析到群名（群值守、卡片、外部助手引用）以及操作人刷新群名时都会保存；
读取不会调用飞书。打开页面时若有未命名的群，每个浏览器会话自动刷新一次，也可随时手动刷新。
无法读取群名的群（例如助手已退群）显示 chat ID。

已连接的助手负责人可以从「群管理」打开已知群的 `/amux`，管理该群，并选择活动话题查看当前专家和状态。
助手工作台使用私聊 `/amux` 的管理页面。已登录的浏览器向运行中的助手请求短期连接码；
用户在新打开的私聊管理卡上填写并确认，将该浏览器绑定到卡片的实际接收者和助手，直到断开或到期。
浏览器呈现当前卡片，调用其中可用的操作。个人定时任务沿用绑定用户的创建者权限，
管理员告警沿用助手负责人权限。打开工作台不会发起 Agent 任务。重启或升级可能关闭后台。

「任务统计」按提交时间汇总已响应 Runtime 上保留的、当前操作者可见的 TaskRun。
可选最近 24 小时、7 天或 30 天，趋势按连续的 1 小时或 24 小时分段。失败数包含超时；
成功率为成功数除以成功与失败之和，已取消和未结束的任务单列。
P50、P95 对有有效起止时间的终态任务按最近秩计算，并显示样本数。分母或耗时样本为空时显示横线。
最近提交的失败任务可打开详情。报告注明 Runtime 响应范围，已清理的任务和离线 Runtime 不在统计范围内。

相同窗口内展示已上报的输入、输出、总 Token、观测到的模型调用次数及分时数据。
模型表按已统计的 Token 总量降序排列，占比分母包含模型未知的用量。
任务数、调用次数和 Token 各自标明覆盖范围。缺少样本时显示「—」，总用量为零时占比也显示「—」。
任务详情展示同一份执行快照。普通 Session 对话不计入此报告。

总览的会话指标可直接打开对应列表，分别查看在线会话、已确认进行中的工作、需要处理的会话和休眠会话。
管理员可返回完整列表、清除筛选，并跨管理栏目搜索。定时任务支持选择当前页允许操作的记录，
核对名称和 ID 后批量暂停或启用，逐条查看处理结果。系统设置支持按配置分组筛选。
变更审阅汇总各组的原值、拟保存值和恢复默认操作，管理员可在保存前丢弃草稿。

设置页由配置参考元数据生成，与 `amux system config` 和生成的配置参考同源。每个配置键按参考分组展示，
附双语说明、默认值和取值范围，覆盖任务清理、broker 回收、Session 分阶段回收、结构化 provider 看门狗
等系统功能以及全部实验功能。可按实验功能、已自定义和可编辑筛选，已自定义的键可恢复默认。
秘密、可执行文件与文件路径、映射类配置以及按助手或按群的配置不在此展示；改变 Hub 身份、连接或准入的键只读。
保存与 `amux system config set` 使用相同校验（含 Session 回收的跨字段校验），基于读取时的版本原子写入全部变更。
多数配置在启动时读取，因此保存后提示重启。

任务记录标明每个任务的来源：定时任务、持久实例、Agent Session（子任务）或直接提交。定时任务启动的任务
链接到对应定时任务并可按其筛选；关联来自每个定时任务保留的运行历史（最近 50 次），会话提示类定时任务
不产生任务记录。定时任务详情页可直接打开其执行记录。持久实例显示归属 Session（名称、来源和专家）、
用途（创建该实例的任务）、最近任务和任务数；未命名的实例以用途作为标题。实例详情页列出其最近任务。浏览器不能把模型或权限字段写入仅包含内容的 Profile。
已有 Session 保留执行快照。暂停 Schedule 不取消已接纳工作；接纳与最终执行结果分开显示。
现有桌面 Gateway 和只读 viewer 保留独立的认证与分享契约。

专家库页面只读列出 Profile；浏览器不会编辑专家的内容、模型或权限字段，内容编辑仍走
先预览 diff、确认后才发布的自然语言流程。每个专家显示助手和群的默认配置、定时任务、
持久实例以及未归档会话中的引用。缺失或无法读取的来源显示为未知，不能据此认定专家未被使用。
此视图并未列出所有可能的引用：群监听或文档评论配置、外部集成以及离线 Runtime 也可能依赖 Pack，
移除前须由操作人另行检查。Pack 页面显示可获取的专家数、已记录版本及按版本回滚。移除需要明确确认，拒绝托管、builtin 和托管 local Pack。
临时开发 Pack 和评估 Pack 只能移除，不能同步或回滚。由开发租约管理的临时 Pack 被移除时，若开发工作区没有未提交的改动，
会一并删除工作区；否则不做任何移除并说明原因，操作人可选择保留工作区和分支后移除 Pack。分支始终保留。
可以保留下载文件。若存在引用或引用情况未知，操作人还须
明确确认承担风险、仍然移除。Session 的启动设置保持冻结，但 Pack 移除后，重启或恢复时可能
无法重新投影 Pack 资源或刷新 Profile。移除检查只是某一时刻的结果，独立设置可能并发变化。
取消注册后若删除下载文件失败，会单独提示且不暴露宿主路径。回滚确认会标明准确版本。
`agent doctor` 这类宿主诊断保留在 CLI：它检查的是控制台所在主机，而不是运行 Session 的 Runtime。

总览展示 Session 生命周期计数、Turn 状态、最近的 TaskRun（含 24 小时成功与失败统计）
和在线助手连接。Turn 状态来自对未归档 Session（至多 16 个，agent 进程在线的优先）的规范回放；
休眠的 Session 没有进程，不会计为执行中或待处理，也不会使总数变为未知。
无法确认 Turn 的在线 Session 在总览和其 Session 页面都显示为未知，已确认的子集不会被当作总数。
每个 Session 只计入一个分类：等待负责人的 Turn 计为待处理，而不是执行中。
任务摘要不含结果载荷并限制任务文本长度；任务索引不可用或超过五秒未响应、或未配置 Bridge 时，
只省略对应区块。生命周期操作跟随 Session 状态和观察到的 Turn。Session 在别处休眠、唤醒或归档时 Hub 不发送事件，
因此打开的 Session 页面会在实时流结束时、以及标签页可见期间每 20 秒重新读取生命周期（不含 Turn 回放）。
重连的 Timeline 事件流从浏览器收到的最后一个事件之后继续，因此被 Hub 中途切断的长历史仍能完整加载；加载期间 Timeline 会标注“正在加载历史”，而不是报告连接丢失。
休眠或归档 Session 的 Timeline 在历史完整后标注为仅历史记录，不再自动重连。
未加密 HTTP 提示适用于非回环 origin；回环 origin（本机使用或 SSH 隧道）不提示。

Session、Task 和 Schedule 使用 Hub 控制面。每个 Runtime 在本机执行工作，并通过
出站 tunnel 连接 Hub。本地使用需要 Hub，但不要求飞书 Bridge。
`local` Target 别名标识配置的本地 Runtime，也适用于 `session list` 过滤，
不要求 Runtime 本身名为 `local`。
`isolation` 命令组管理 Principal 账号、别名、委派授权和隔离 helper 服务；
隔离与凭据访问规则遵循 Task 模型。

`bridge feishu group-settings` 管理本机安装的群默认设置。命令要求开启默认关闭的
`bridge.feishu.group_settings.enabled` 实验；在私聊 `/amux` 的实验功能页开启并重启后
再配置群。关闭实验保留群配置和关联，但独立配置群暂停新任务，重新开启后恢复。
`show <chat-id>` 导出完整 JSON 快照，版本 0 表示尚未保存群配置。
`apply <chat-id> --file <json|->` 校验并保存完整快照，以版本作比较并交换令牌。
`new-conversation <chat-id> --expected-version <n>` 退役群连续会话的默认指针，
已接受的任务继续完成。命令在 Hub 主机操作本地 Bridge 数据库，不跟随远端 Hub 地址。
`--profile` 选择 Bot 作用域，必须匹配 JSON 中的范围；Session 启动时再次校验执行可用性。

Target 标识 Runtime 的位置。Session 是与一个智能体持续进行的对话；Task 是有结果的
有界执行。Profile 引用选择专家内容。支持的内置 Profile 为 `builtin/codex`、
`builtin/claude` 和 `builtin/pi`，默认是 `builtin/codex`。
内置 Profile 使用 v2，只保存内容。amux 调用方为命名快捷入口提供 Runtime、模型和权限默认值；显式执行选择优先，解析后的执行设置冻结到启动快照。外部 v2 Profile 仍需调用方提供 Runtime。
新建 Session 省略权限参数时默认使用原生 bypass，覆盖外部专家和直接引擎启动；显式权限参数优先。
显式指定 Runtime 时，即使模型名不在 Runtime 建议列表中，也原样传给原生 Agent。
Pack 不声明模型允许列表。

`session set-model` 和 MCP `amux.session_set_model` 保留 Session 启动快照中显式
选择的 Runtime，按该 Runtime 的模型策略解析目标模型，同时保留冻结的 Profile 身份
与思考强度，不重新套用源 Profile 的模型允许列表。目标模型不支持已选思考强度时，
在修改运行中 Session 前报错。

所有 Session 使用相同的行式终端 UI。提交的文本进入 Session 队列；
`session queue` 查看待处理输入，`session queue cancel` 和 `session queue clear`
分别移除单条和全部条目。Detach 只结束 UI 连接，不结束 Session。原始字节输入和终端尺寸调整不是 transport
操作。重启、恢复和模型切换遵循所选 Agent 的能力。
兼容 Codex 的 Provider 原生历史缺失时，重启、恢复和自动唤醒使用可用的 amux 对话
记录恢复，同时保留 Session 身份、工作区与执行设置。

`amux setup` 接受 `local`、`hub`、`remote`、`feishu` 和 `feishu-local` 目标；
`amux setup local` 配置本地 Hub 和 Runtime，在支持的宿主上使用原生服务管理。
`amux install --source <directory>` 安装本地二进制。
`amux update --source <directory> --restart` 更新已有安装，无需重复 setup。
Linux 更新会同时从同一发行包刷新已安装的隔离 helper 和 materializer。安装和托管更新
将 helper 专用二进制目录设为 `0755`，使隔离用户可以执行 helper。更新通过 root 或
非交互 sudo 执行，保留原 systemd unit 与隔离配置；仍有活跃隔离 launch 时拒绝替换。
空闲 helper 会持有与更新器生命周期绑定的启动保护，避免新会话与重启发生竞态。
不支持该能力的旧 helper 需要在维护窗口先停止后进行一次性迁移；已停止的服务保持停止。
helper 更新失败会在普通服务重启前返回更新失败，消除原因后重试 `amux update` 即可。
未安装 helper 的机器不会因此安装或开启隔离。Linux 发行包必须包含配套 helper。
旧安装器交接给新 CLI 后，安装收尾可从尚未清理的原发行包补齐被跳过的 helper，
但必须先核验包内 CLI 和 Runtime 与已安装文件一致。

升级如果需要重启服务或替换已安装的 Linux helper，会先通过本地 Runtime 协调，再替换
二进制。维护期间暂停新启动、新输入和新 TaskRun，等已接收的工作完成；等待期间仍可
答复权限请求或中断。执行 `amux update --restart` 时，符合条件的运行中 Session 会保留
broker。新 Runtime 接管原轮次，从持久化的事件游标继续接收输出，无需重发请求。排队输入及
TaskRun 先执行完毕。派发尚未确认、权限等待中、持有本轮专用写入授权或无法接管的轮次会等到安全边界。替换已安装
的 Linux helper 前需要排空它管理的隔离进程。`--restart-sessions` 会排空并重启 Session
进程。默认等待五分钟（`--drain-timeout`），超时会在替换前终止升级并恢复接收工作。
需要重新启动的会话在进程停止前纳入持久恢复名单，服务重启完成后恢复。原本已休眠的
会话保持休眠。可续期租约和持久
恢复名单跨 CLI 交接及 Runtime 重启保留；升级进程退出后自动恢复。恢复失败会报告
并重试，不静默丢弃名单。恢复在会话之间让出执行锁。本轮超时后，下轮先处理来不及尝试的
会话。只有恢复没有进展时才延长重试间隔，恢复任一待处理会话后重置间隔。
只要 Runtime 的待恢复会话数持续下降，升级命令就继续等待。
升级先刷新本地 Hub，再刷新 Runtime。启动收尾时，新启动的 Runtime 会继续向 Hub 注册。
升级重启服务后，命令最多等待五分钟，让本机 Runtime 就绪。会话恢复期间连续两分钟没有进展时，CLI 结束等待，Runtime 继续重试。
维护期间暂停原生目标的后续轮次准入，保留授权，结束后恢复。
维护协议仅供本地管理，不通过 Hub 或隧道暴露。只支持排空维护的 Runtime 首次升级时
沿用排空流程。尚不支持协议的旧 Runtime 仍依赖 helper 的安全保护；有活动进程时
需要一次维护升级。helper 的最终保护仍是权威检查，
包括对孤儿进程的保护。

公共版本默认从 `amuxos/amux-releases` 的平台清单更新。`AMUX_RELEASE_URL` 可覆盖
来源；发行版仍可使用 `AMUX_SCM_LATEST_URL` 和已有归档格式。清单下载必须在解包前
通过 SHA256 校验。默认不配置 authoring runtime 下载源；可选 authoring 能力不可用
时，核心安装仍可继续。
发行版可通过 CLI 的 `SetupCommands` hook 在 `amux setup` 下注册可选组件的
显式安装子命令。构建命令树或执行核心安装、升级均不会运行这些安装器。

`scripts/install.sh` 为公共源码构建和本地发行二进制提供统一安装入口。独立脚本
还可下载公共最新版本，或通过 `--version vX.Y.Z` 选择版本。源码 checkout 中仍默认
从源码构建。下载时先解析一次版本，再下载该版本的平台包及校验文件。发行包包含
匹配的 Claude SDK sidecar；Claude 仍需 Node.js 22 或更新版本。脚本检测
已安装的 `codex`、`claude` 和 `pi`，检测到多个时提示选择，并接受 `--runtime`
（`--provider` 为别名）以支持非交互选择。所选 Runtime 对应 `builtin/codex`、
`builtin/claude` 或 `builtin/pi` Profile；缺少 Runtime 或 Profile 无效时在安装前
失败。原生 Agent 自行管理登录。Claude 源码安装还会准备并安装其 SDK sidecar。
脚本配置本地系统和 shell PATH。可选 `--feishu` 先完成 Bot 配置，再检查 Bot
Profile 或绑定 Session。`--interaction-mode singleton` 为安装器默认值，创建并
绑定命名 Session；`thread` 为新对话保存所选 Profile、Runtime 和 Model。
安装不会发送 smoke 提示词或聊天消息。重复运行复用兼容的 singleton 绑定，
拒绝冲突绑定，不替换用户的 Session。

替换已有安装前，脚本将经过验证的二进制及 Claude sidecar 暂存到 amux 数据目录
之外，检查所选 Agent，并停止 Pack autosync 和本地系统。停止失败会中止替换。
普通重复安装保留配置、凭据、Session 和 Pack 数据，启动新二进制，并仅在 autosync
原先运行时恢复它。`--clean` 显式执行清空数据的卸载，再重新配置本地系统；它会
删除 amux 配置、凭据、日志、Session 和托管 Pack 数据，需要重新配置飞书。
原生 Agent 的安装及自身登录信息不受影响。暂存允许安装源二进制或 sidecar 位于
被清理的目录内。脚本拒绝危险的清理根目录，以及位于清理根目录内的 singleton
工作区。源码 checkout 同样必须位于清理根目录之外。卸载停止 Pack autosync、
本地 Runtime/Hub 及已登记的独立 MCP/GUI 服务；停止失败时，在删除二进制、PATH
条目或数据前返回错误。MCP/GUI 进程由其外部宿主负责重新启动。

配置发现与生成文档描述可用的配置键。通用配置命令在写入前拒绝未知键。
Hub 不可用时，Agent Pack、凭据操作和本机系统恢复仍可工作。
隔离和凭据访问遵循 Task 模型。凭据命令示例使用公共 Provider 平台；
发行版可在启动注册时追加自身 Provider 集成的示例。
Persistent Instance 的中断同样遵循 Task 模型：它取消当前 owner TaskRun，保留实例的
恢复能力，不依赖 Provider 的 interrupt 确认来判断该次执行的最终状态。

Task 事件 JSON 流通过 `kind=usage` 暴露数值型 `usage` 对象，包括 child 最新的规范化
快照，以及可选的 Provider thread `cumulative_*` 累计值。`task logs --json` 保留该对象；
纯文本日志不逐条打印用量更新。累计范围由 Task 模型定义。

`amux memory search|show|upsert|forget|export` 通过 Hub 管理 Markdown 记忆，不依赖
Agent Profile 或 Runtime。search 和 show 返回有界 JSON，包含版本和续读信息。
upsert 从 `--file` 或标准输入读取 UTF-8 正文；upsert 和 forget 必须指定
`--expected-revision`（之前读到的 hash，新建用 `absent`）。export 将单份完整文档写到
标准输出，分页期间版本变化则报错。export 仅输出纯文本；search、show、upsert 和
forget 接受 `--json`。命令和 `amux.memory_search|get|upsert|forget`
MCP 工具不接受作用域或 Principal 覆盖参数：Hub 认证调用方并选择作用域。
受管进程将冻结的 `AMUX_MEMORY_BINDING` 作为前置条件传入；缺少绑定的旧受管进程
必须新建对话。关闭记忆后，运行时 MCP 发现不展示记忆工具，直接调用也会拒绝；
关闭不会删除文件。详见[记忆模型](agent-memory-product-model.zh-CN.md)。

生成的 CLI 参考是完整的命令与选项契约，包含平台限制。修改命令元数据后需重新生成。

应用实现位于可导入的 `app/cli`、`app/hub` 和 `app/runtime` 包。
`cmd` 入口选择公共默认值。独立发行版 module 可以注册扩展后调用相同应用入口；
它依赖本 module，并拥有自己的配置、发行源与附加命令行为。

`agent list` 和 Hub 的专家发现共用 registry 中的开发库判断：开发来源元数据、
临时/评估标记或旧的 `-dev` 后缀。`--all` 包含这些专家，`--dev` 仅显示这些专家。
单个 Pack 加载失败不影响其他正常专家；CLI JSON 与 Hub 响应通过 `profiles_error`
返回诊断，CLI 人类可读输出在 stderr 提示。`agent local create --description`
将用途摘要保存到 Pack。

## 离线专家渲染

`amux agent render` 通过 `--runtime` 和 `--model` 独立于专家引用选择执行配置。
外部 v2 专家必须显式指定 Runtime，否则在写入任何输出前报错；内置快捷入口可使用 amux 的调用方默认值。渲染只为所选引擎投影内容，
不会启动引擎；执行权限仍由调用方通过原生启动参数提供。

本地专家创建和编辑只产出内容型 v2 Pack。创建入口不接受 `--type`、`--model`、
`--permission`；运行设置在启动时选择。旧版 Pack 会报版本不支持，不改写用户文件。

隐藏的运维命令 `agent local convert-v2 --expected-revision <完整 revision>`
显式将托管的 v1.1 Local Pack 转换为 v2。它移除执行字段和 Provider 源文件，
重新编译并校验内容，再通过专家库锁和 revision CAS 发布新提交。
旧提交和已物化的历史快照保持不变。未发布的空专家库只转换源码框架，
不会注册空 Pack；已为 v2 的源码保持同一 revision。安装和常规编辑不调用转换。
运维人员需在启动时独立提供 Runtime、模型和权限等执行设置。

## 每日清理

系统级 `maintenance.daily_cleanup.enabled` 默认开启。Hub 即时读取开关，支持普通话题与用户隔离话题；
按 Hub 本地时区每天 06:17 对每个 Runtime 执行一次。调度不依赖 cron，也不启动 Agent。
结果持久化以避免重启后重复清理；通知失败只重试投递，不重复删除。
`amux system cleanup` 预览相同清理逻辑；`--apply` 执行并通知已配置的 Bot 管理员。
该系统操作只允许宿主管理者调用，不向 Agent 凭据或普通已登记用户开放。

清理复用已归档 Session 和保留七天的终态 Task 生命周期接口。报告统计通过 Task 清理
移除的子会话。子会话仍可运行或恢复时，过期任务延后清理。已归档或休眠会话的
broker 停止后，会话残留清理可移除至少三小时前的 broker PID 和日志文件，保留会话记录、
回放及恢复数据。清理保留仍被引用的工作区和 Provider 线程、近期孤立数据、显式保护路径及凭据。
不清理全局 `/tmp`；权威状态读取失败时停止相关删除，不通过符号链接越出受管目录。
Provider 特定布局由发行版注册；principal 文件通过现有特权 helper 处理，不授予 Runtime
宽泛 sudo。较大的引用快照通过密封文件描述符传递，让 helper 在套接字消息大小限制内
检查完整快照。日志有大小上限，SQLite 空闲页超过 300 MiB 时才压缩。

## 配置 Codex 启动程序

`adapter.codex.executable` 指定兼容 Codex 的启动程序（PATH 中的名称、绝对路径或 `~/` 路径）；留空使用 `codex`。该值是程序路径，不是 shell 命令。Hub 将配置传递给新 Codex Session；模型发现也在选中的 Runtime 上使用同一个程序。Runtime 按执行环境 HOME 展开 `~/`。Session 保存启动程序，重启、恢复和切模型均沿用；修改配置只影响新 Session。缺少该字段的已有 Session 继续使用 `codex`。所有者私聊 `/amux` 的实验功能表单可修改此实例级配置，保存并重启后生效。路径必须在选中的每个 Runtime 上存在，不会修改远端配置文件。

注册的 app-server 集成复用执行程序设置、所有者实验功能表单、执行节点路径解析和 Session 启动路径快照。原生模型发现使用同一个程序，不回退静态原生目录；Provider 和模型服务条目保持独立。

运维者可执行 `amux bridge feishu onboarding --profile <name>` 向已保存的负责人
发送引导卡。加 `--capabilities` 改为发送能力广场，配合 `--enable-daily` 从次日开启
每日能力推荐。不传 `--enable-daily` 时发送广场不改变推荐偏好。
两种方式均不会启动第二个事件消费者、重置配置或重发任务。

## 通过终端访问 MCP 工具

`amux mcp call <tool>` 从标准输入（或 `--input-file`）接收 JSON 对象，
输出 JSON 格式的 MCP 工具结果。当引擎未向模型展示已注册的 amux 工具时，
此命令提供终端调用通道。它使用与 `amux mcp` 相同的启用工具注册表、SDK
Schema 校验、调用者凭据和 Hub 授权，不绕过权限，也不改用本地专家注册表。
同次调用自动拼接传输结果分块；`profile_list` 等业务分页仍需沿 `next_cursor` 查询。
工具错误保留 `isError` 并返回非零退出码。未知工具、禁用 MCP 和无效输入均在执行前失败。

MCP `session_stream` 在未指定目标机器时，从调用者可见的会话列表解析目标。
同名会话存在歧义时要求指定目标，不默认选择第一台匹配的机器。

MCP 定时计划创建、详情和列表保留 Unix 数字时间戳，非零时同时返回 UTC RFC3339
格式的 `next_run_at_iso` / `last_run_at_iso`。助手可直接引用，避免猜时区或心算时间戳。
