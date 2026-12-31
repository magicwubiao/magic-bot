# Changelog

## 0.5.1（未发布）— 能力补齐、安全加固与交互体验优化

### 基础功能查漏补缺（第二轮）
- **群聊隔离、历史与流式**：群聊会话按账号作用域隔离（`u<id>` / `k<keyid>` / `anon`），合并记录持久化到会话存储；新增 `POST /api/group/chat/stream`（SSE `delta` / `done` / `error`）、`GET /api/group/{id}`（历史）、`DELETE /api/group/{id}`（清空）；控制台群聊页重写为消息流界面，支持流式输出与停止生成
- **会话管理**：`PATCH/PUT /api/sessions/{id}` 重命名会话（最长 120 字符）；`GET /api/sessions?q=` 按标题/ID 跨分页搜索；schema v7 为 `chat_sessions` 新增 `title` 列；对话页历史下拉改为搜索面板，支持逐条重命名、删除与加载更多
- **个人资料与团队管理**：`PATCH/PUT /api/auth/me` 修改显示名称（账号安全页新增个人资料面板）；`PATCH /api/team` 改名、`DELETE /api/team` 解散/退出、`PATCH /api/team/members/{id}` 调整成员角色（owner 不可修改），团队页新增对应按钮与角色选择
- **工作区与知识库上传**：新增 `POST /api/workspaces/{bot}/dirs` 新建目录与 `POST /api/workspaces/{bot}/rename` 重命名/移动；工作区页支持多文件上传、新建目录与重命名；知识库页改为 multipart 上传（文本 / PDF / Office 文档）
- **审批 / 通知 / 发票 / 渠道**：审批列表支持 `status` 筛选与 `offset` 分页，页面支持展开完整参数；通知支持单条已读 `POST /api/notifications/{id}/read` 与单条删除 `DELETE /api/notifications/{id}`，铃铛面板不再打开即全部已读；团队页新增发票记录列表与管理员退款；新增 `GET /api/channels` 与「消息渠道」页面展示各渠道启用状态与回调地址（不暴露密钥）
- 新增网关与底层测试：群聊隔离/历史/流式、会话重命名/搜索/分页、团队改名/角色/退出/解散、工作区目录/重命名、通知单条操作、渠道列表、个人资料修改，以及会话标题与搜索的 SQL/文件双后端测试

### 基础增删改查补齐（机器人 / 知识库 / 技能 / 例行任务 / 提醒 / API Key）
- **机器人管理**：新增控制台「机器人」页面与 `POST /api/bots`（创建运行时机器人）、`PATCH /api/bots/{name}`（编辑显示名、系统提示词、模型、工具、技能、MCP、知识库、连接器并热重建）、`DELETE /api/bots/{name}`（删除动态机器人）；`GET /api/bots` 增加 `display_name` / `dynamic` 字段，`GET /api/bots/{name}` 返回动态机器人 `spec`；`config.json` 静态机器人只读并在界面标注。
- **知识库**：`PATCH /api/kb/{id}` 修改名称与描述；`GET /api/kb/{id}/documents/{docId}` 读取文档内容；`PUT/PATCH /api/kb/{id}/documents/{docId}` 修改标题/正文并重新切片（配置向量模型时重新向量化）；前端知识库与文档均支持编辑。
- **技能**：`PATCH /api/skills/{id}` 支持改名（重名返回 409），前端新增编辑表单。
- **例行任务 / 提醒 / API Key**：前端例行任务支持编辑（复用已有 `PATCH /api/routines/{id}`）；`PATCH /api/reminders/{id}` 修改内容与时间；`PATCH /api/keys/{id}` 修改名称、RPM 与月度 Token 上限。
- **系统管理**：管理员可修改用户显示名称。
- 新增 `internal/gateway/crud_api_test.go` 覆盖以上接口。

### 普通用户自助注册开关
- 管理员可在控制台「用户管理」开启/关闭普通用户自助注册（`GET`/`PATCH /api/admin/settings`，持久化到 schema v6 `app_settings` 表，覆盖 `allow_registration` 配置默认值，无需重启）；开启后登录页显示「注册新账户」入口，新注册账户角色为 `user` 并纳入审计日志。

### 多语种支持（中文 / English）
- 新增零依赖前端国际化模块 `web/src/i18n.ts` 与英文词典 `web/src/i18n.en.ts`（约 700 条文案，支持 `{name}` 占位符插值与 `{n}` 单复数）；以中文原文为键，缺省自动回退中文。
- 首次访问按浏览器语言自动选择，手动切换后持久化到 `localStorage["mb-lang"]`；同步更新 `<html lang>` 与浏览器标签标题。
- 语言入口：顶栏语言按钮、登录/注册/找回密码页右上角语言按钮、`Ctrl/Cmd+K` 命令面板「切换语言」；切换无需刷新且保留当前页面状态（含进行中的对话流）。
- 中英文化覆盖：登录注册与邮箱验证、侧边栏与页面标题、对话页（流式状态、Markdown 代码块复制、消息操作）、知识库、技能、例行任务、提醒、审批、媒体、连接器、模板市场、工作区、API Keys、用量计费、团队套餐、账号安全、管理后台，以及确认/输入弹窗、Toast、命令面板、通知中心；相对时间、数字与日期格式（`zh-CN` / `en-US`）与列表分隔符同步切换。
- 说明：Go 服务端直接返回的消息（部分 API 错误、邮件正文、IM 渠道回复）暂保持中文，后续可按 `Accept-Language` 本地化。

### 用户交互体验优化（Web 控制台）
- **对话页**：回复支持 Markdown 渲染（标题/列表/引用/表格/链接/代码块，代码块带语言标签与一键复制，全程 React 节点构建、不做 HTML 注入）；生成中可点击停止按钮（AbortController 取消请求，保留已生成内容并标注「已停止生成」）；消息支持复制与重新生成，失败时显示错误卡片并可重试，未收到任何内容时自动回填输入框与图片；首个 token 前显示输入中动画；用户上滚阅读历史时不再强制吸底，出现「回到底部」按钮；按机器人与会话保存未发送草稿；清空会话改为二次确认。
- **全局反馈**：Toast 升级为可堆叠通知（成功/错误图标、点击关闭、自动消失，`aria-live` 播报）；接口层统一处理网络不可达、常见 HTTP 状态默认文案，并在会话过期（401）时自动回到登录页并提示。
- **对话框**：新增统一风格的自定义确认/输入弹窗（危险操作红色确认、焦点管理、Esc 关闭、Tab 循环、遮罩点击取消），替换全部 20 处原生 `window.confirm` / `window.prompt`。
- **导航与快捷键**：新增 `Ctrl/Cmd+K` 命令面板（模糊搜索全部页面与「新对话 / 切换主题 / 退出登录」操作，支持方向键与 Enter）；顶栏新增搜索入口；侧边栏「新对话」从任意页面触发都能正确清空缓存；页面标题同步到浏览器标签；移动端抽屉支持 Esc 关闭；导航项补充 `aria-current`。
- **通知中心**：支持 Esc 关闭与 `aria-expanded`，时间改为「刚刚 / N 分钟前」相对格式。
- **可访问性**：交互元素统一 `:focus-visible` 焦点环；尊重 `prefers-reduced-motion`。

### 功能缺口补齐（PDF / 在线支付 / 通知与提醒 / 检索 / 沙箱 / 安全 / 邮箱 / 企业登录）
- **PDF 中文支持**：`internal/docgen` 生成的 PDF 对非 ASCII 文本改用 Type0 字体（`STSong-Light` + `UniGB-UCS2-H`）与 UTF-16BE 十六进制字符串，中英混排与 emoji 可正常显示/提取；ASCII 文本仍走 Helvetica，体积不变
- **在线支付与发票**：`POST /api/billing/orders/{id}/pay` 创建 Stripe Checkout Session 并返回 `checkout_url`；`POST /api/billing/payment/webhook` 校验 `Stripe-Signature`（HMAC-SHA256 + 5 分钟容差）与金额后幂等结算（订单置 paid、套餐生效、生成发票、写入通知）；新增 `GET /api/billing/invoices`、`GET /api/billing/invoices/{id}`、`POST /api/billing/invoices/{id}/refund`（调用 Stripe `/v1/refunds` 并标记已退款）；schema v5 为订单增加 `provider`/`provider_ref`，新增 `billing_invoices` 表；配置 `billing.payment`
- **提醒管理与站内通知中心**：`internal/notify` Hub 按用户维护最近 100 条通知与未读数，SSE 端点 `GET /api/notifications/stream` 实时推送；`GET /api/notifications`、`POST /api/notifications/read`；`GET/POST /api/reminders`、`DELETE /api/reminders/{id}`（仅本人或管理员）；提醒/例行任务结果、审批通知投递到 Web 控制台不再丢弃；前端新增「提醒」页面与顶栏通知铃铛（含 SSE 订阅与 30s 轮询兜底）
- **知识库 ANN 向量索引**：`internal/kb` 新增 IVF 索引（向量归一化、k≈√n 质心、Lloyd 迭代 8 轮、nprobe 2–8；<256 条走精确检索），带 2 分钟 TTL 内存缓存与写入/删除失效（`Invalidate`），检索先取 ANN 候选再与关键词候选融合打分
- **MCP HTTP+SSE 传输与审批**：`transport: "sse"` 支持旧版 HTTP+SSE（GET 流等待 `endpoint` 事件、POST 到会话端点、响应经流返回）；`ask_first` 默认加入 `mcp_*`，MCP 工具调用默认需要人工审批
- **提示注入防护与工具输出隔离**：`internal/bot/guard.go` 提供中英文注入/越狱/角色覆盖/提示词窃取等正则启发式（含零宽字符隐藏检测）；入站检测命中 `injection_action: "block"` 时拦截；工具结果以 `<untrusted_tool_output tool="..." warning="...">` 包裹并补充系统提示安全规则；`safety.prompt_injection` / `injection_action` / `isolate_tool_output` 可配置
- **命令沙箱与无头浏览器**：`shell_exec` 在 Linux 自动探测并启用 `bwrap`/`firejail`（`sandbox.mode`: `auto`/`bwrap`/`firejail`/`none`），只读根文件系统并仅可写工作区；`browser_open` 支持 `render` 参数，遇到 SPA/含脚本页面自动调用本机 Chrome/Edge/Chromium `--headless=new --dump-dom` 执行 JavaScript 后返回渲染结果，失败回退静态 HTML
- **邮箱认证**：入站邮件支持 SPF（`ip4/ip6/a/include/redirect/all` 与限定符）、DKIM（rsa-sha256，simple/relaxed 规范化，DNS TXT 公钥验签）与 DMARC（`_dmarc` 策略、对齐判定），结果写入消息前缀 `[mail-auth]`，`auth_policy: "reject"` 可丢弃未通过 DMARC 的邮件；出站邮件支持 DKIM 签名（`DKIMSignature` 头）；配置 `gateway.email.verify_inbound` / `auth_policy` / `dns_resolver` / `dkim_*`
- **SCIM 2.0 用户供给**：`/scim/v2/ServiceProviderConfig`、`/Users`（列表/filter/startIndex/count/创建）、`/Users/{id}`（GET/PUT/PATCH/DELETE 软禁用）、`/Groups`（空列表）；Bearer Token 或 `X-API-Key` 鉴权；配置顶层 `scim`
- **SAML 2.0 SP 登录**：`/api/auth/saml/metadata`（SP 元数据）、`/api/auth/saml/start`（HTTP-Redirect AuthnRequest，state 与 Cookie 双重校验、限流）、`/api/auth/saml/acs`（HTTP-POST 断言消费：XML 签名验签、防断言包装（Reference 必须指向被签元素）、Conditions/Audience/Issuer 校验、允许域名、自动建号与邮箱关联）；`/api/auth/providers` 返回 `saml`；配置 `sso.saml`
- **压测与安全回归**：新增 `scripts/loadtest.py`（标准库并发压测，输出 RPS 与 p50/p90/p95/p99 延迟）；新增网关安全回归测试（新控制台端点鉴权、Cookie 写操作 CSRF、通知跨用户隔离、提醒归属校验、SCIM filter 注入、SAML 未签名/错误签发者/受众不符）；版本号升至 0.5.1

### 设计缺陷修复（安全 / 多租户 / 数据层 / 一致性）
- **聊天用量纳入计量**：Bot 每次模型调用经 `Manager.SetUsageSink` 汇总 Token 并写入 `usage_events`（含 request_id / 账号 / API Key / 模型 / 成本 / 耗时），与 `/v1` 网关共用月度配额与报表；例行任务触发的回合归属任务 owner
- **防套餐自升级**：`POST /api/billing/subscription` 仅管理员可调用（普通用户 403，走订单确认流程）；`POST /api/team` 普通用户只能创建默认套餐团队；团队 `token_quota` 按 `plans.monthly_tokens` 初始化（此前恒为 0）
- **审批（HITL）身份隔离**：`approvals` 新增 `requester` 列（schema v4，按身份前缀 `user:` / `telegram:` / `slack:channel:` / `conv:` 记录）；非本地账号不再被强转成 `user_id=0` 共享审批；`GET /api/approvals` 对普通用户仅返回本人请求，`GET/POST /api/approvals/{id}(/resolve)` 校验请求者或管理员（403）
- **长期记忆按身份隔离**：`remember` / `recall_memory` 与系统提示词记忆读取统一走 `tool.ResolveMemoryPath`，按账号 / 平台用户 / 会话分文件存储，不再跨租户共享 `<bot>.md`（兼容无身份的旧调用回退到原路径）
- **入口权限与配额补齐**：`/api/group/chat`、`/api/media/transcribe|speech|image`（含用量记账）、`/api/routines` 创建与立即执行、`/api/events/*`（普通用户只能触发自己的例行任务）、模板安装（新增每用户动态 Bot 上限 10）与 `/api/skills/record` 均校验 `canUseBot` 与配额；普通用户不可向外部渠道（telegram/slack 等）投递例行任务
- **技能提炼会话隔离**：`POST /api/skills/record` 仅在静态/匿名调用时才回退无命名空间会话 ID，普通账号只能读取自己的会话
- **会话存储与查询**：SQLite 改为 WAL 多连接（文件库最多 8 连接、`_txlock=immediate`，`:memory:` 保持单连接）；会话保存从「全删重插」改为增量重叠比对（只删除被裁掉的前缀并追加新消息）；`listSQL` 消除 N+1；新增 `ListSummaries` 在 SQL 层分页/过滤/计数，`GET /api/sessions` 不再全量拉回内存分页
- **会话锁内存泄漏**：`Bot.locks` 改为带引用计数的 map，回合结束归零即回收
- **团队归属一致性**：`CreateTeam` / `AddTeamMember` / `RemoveTeamMember` 事务化并同步维护 `users.team_id` 与 `team_members`（v4 自动回填），`UserMetaByID` 以 `team_members` 为准；冲突返回 409
- **运行时注册表并发安全**：`mediaByBot` / `workspacesByBot` 访问加读写锁，动态 Bot provisioning 加互斥锁，避免 HTTP goroutine 并发写 map
- **客户端 IP**：`clientIP` 支持 `X-Forwarded-For`（首个合法 IP）与 `X-Real-IP`，回退 `RemoteAddr`
- **配置解析一致性**：默认请求体上限统一为 8 MiB（config 与 httpapi 一致）；修正 `workspace` 配置注释；配置 JSON 启用 `DisallowUnknownFields` 并拒绝尾部多余数据，拼错字段启动即报错
- **前端缓存隔离**：退出登录或切换账号时调用 `resetChatCache()` 清空模块级聊天缓存，避免跨账号残留
- **错误信息脱敏**：技能提炼、例行任务触发、媒体上游调用、OAuth 换 token、动态 Bot provisioning 等不再把上游 `err.Error()` 直接返回客户端（细节仅写日志）
- 文档同步：README / SECURITY / CHANGELOG 更新订阅权限、审批隔离、记忆隔离、XFF 信任边界与 SQLite 多连接说明

### 安全隔离
- 技能按 owner 隔离：`skills` 表唯一约束改为 `(owner_id, name)`；`skill_list/skill_read` 只读系统与本人技能，`skill_save` 不再覆盖他人/系统技能；`GET /api/skills/{id}` 校验所有者或管理员
- 例行任务工具按会话 owner 隔离：`routine_create/list/delete/run` 只作用于当前账号自己的任务
- 动态 Bot 归属：`Manager` 记录 owner（`SetOwner/OwnerOf/Remove`），`/api/bots` 对普通账号隐藏他人私有 Bot；聊天、清空会话与 `/api/reset` 校验 `canUseBot`；`GET/DELETE /api/bots/{name}` 支持查询与卸载动态 Bot（仅 owner/admin，删除 `dynamic_bots` 记录并注销运行时 Bot）
- 模板私有可见性修复：私有模板的详情、编辑与安装均校验所有者/管理员；模板编辑接口 `PUT/PATCH /api/templates/{id}`（支持部分字段与 spec 合并）

### 账号安全与团队协作
- 修改密码 `POST /api/auth/change-password`（校验旧密码、撤销其他会话）
- 登录会话管理：`GET /api/auth/sessions`、`DELETE /api/auth/sessions/{id|others}`、`POST /api/auth/logout-all`
- TOTP 两步验证（RFC 6238，无需外部依赖）：`GET /api/auth/2fa`、`POST /api/auth/2fa/setup|enable|disable`，登录时校验 `totp` 字段
- 邮箱验证与密码重置：`POST /api/auth/forgot-password`、`/reset-password`、`/verify-email`、`/resend-verification`；配置 `gateway.email.smtp_host` 后启用邮件发送（465 隐式 TLS / 其他端口 STARTTLS），未配置时禁用并返回 501
- 团队邀请：`GET/POST /api/team/invites`、`DELETE /api/team/invites/{id}`、`POST /api/team/invites/accept`（7 天有效、邮箱匹配、席位与重复邀请校验）
- 计费订单：`GET/POST /api/billing/orders`、`GET/DELETE /api/billing/orders/{id}`、`POST /api/billing/orders/{id}/confirm`（管理员确认收款并生效套餐）
- 模型单价覆盖：`GET /api/pricing` 返回配置单价与数据库覆盖，`PUT/PATCH/DELETE /api/pricing/{model}` 由管理员维护，网关记账优先使用覆盖单价

### OpenAI 网关与媒体 API
- 新增 `POST /v1/completions`、`/v1/responses`（含流式事件）、`/v1/embeddings`、`/v1/audio/transcriptions`、`/v1/audio/speech`、`/v1/images/generations`
- `Manager.ResolveMedia` / `EmbedModel` 支持按 model 或 `provider/model` 解析媒体/嵌入模型
- `/api/media/*` 支持 `bot` 参数解析目标 Bot 的媒体服务；`speech` 支持 `format=json` 返回 `mime/audio_base64/data_url`；`parse` 支持 multipart `file`、`content_base64/data_base64/data_url`
- 新增 `HTTPServerOptions.WorkspaceResolver`、`MediaResolver`

### 渠道多模态与知识库
- Telegram 语音/音频消息自动转写（`TelegramOptions.Transcribe`，使用 Bot 所配 provider 的 `stt_model`）；图片下载统一走 `fetchFile`
- 飞书 `image` 消息下载图片并作为多模态输入；Slack `file_share` 事件下载图片附件
- 知识库上传直接支持 PDF / DOCX / XLSX / PPTX 提取文本（`docgen.Extract`），其他不支持二进制返回 415
- 知识库检索改为混合打分：存在兼容向量时 `0.7*向量 + 0.3*关键词`，否则回退关键词检索

### 工作区控制台与数据库
- 工作区 HTTP API：`GET /api/workspaces`、`GET /api/workspaces/{bot}/files?path=`、`GET/PUT/DELETE /api/workspaces/{bot}/files/{path}`（列表/读取/下载/写入/追加/删除；2 MiB 限制；`/api/workspaces/*` 校验 Bot 可见性与 owner，隐藏 `.browser`）
- 前端新增「工作区」页、「账号安全」页（改密/会话/2FA/邮箱验证/接受邀请）、模板市场搜索/分类/排序/编辑/公开控制、团队邀请与订单管理、单价覆盖管理、媒体页 Bot 选择、登录页找回/重置/验证邮箱与 TOTP 输入
- 数据库 schema v3：`skills` owner 唯一约束、`users.email_verified`、`user_totp`、`user_tokens`、`team_invites`、`billing_orders`、`model_pricing`（自动从 v2 迁移）

## 0.5.0 — Grok Bot 能力对齐版

### 工作区、终端与浏览器（`internal/workspace`）
- 每个 Bot 独立持久工作区（默认 `<data_dir>/workspaces/<bot>`，可配 `workspace`），`Resolve` 阻止路径穿越、绝对路径与符号链接逃逸
- 工具：`workspace_list/read/write/delete`、`shell_exec`（Windows `cmd /C` / 其他 `/bin/sh -c`，默认 30s 超时可配、64KB 输出上限、`MAGICBOT_WORKSPACE` 环境变量；`allow_shell` 可关闭）、`browser_open`（仅 GET，标题/正文/链接提取，cookie 持久化到 `<root>/.browser/cookies.json`）
- 默认策略：`shell_exec`、`workspace_delete` 进入人工审批（见下）

### 人工审批（`internal/approval`）
- Bot 配置 `ask_first`（工具名或 glob，未配置时默认 `["shell_exec","workspace_delete","email_send"]`；显式 `[]` 关闭）命中时同步阻塞等待裁决，默认 120s 超时=拒绝；`anti_jobs` 硬拒绝
- 审批落库 `approvals` 表（状态、审批人、理由、时间），`Manager.SetNotify` 向来源 IM 渠道推送审批消息
- HTTP API：`GET /api/approvals`、`GET /api/approvals/{id}`、`POST /api/approvals/{id}/resolve`（owner 或管理员，非 pending 返回 409）

### 技能（`internal/skill`）
- 技能存 SQLite（`skills`）：`PromptFor` 将 Bot 配置 `skills`（或 `["*"]` 取全部启用技能）渲染为系统提示词段落（单技能 8k rune、总 20k rune、最多 20 个）
- 工具 `skill_list` / `skill_read` / `skill_save`；`POST /api/skills/record` 用模型从会话历史提炼技能（严格 JSON：name/description/content）
- 管理 API：`GET/POST /api/skills`、`GET/PATCH/DELETE /api/skills/{id}`（启用/停用、所有者或管理员校验、审计）

### 例行任务（`internal/routine`）
- 自研 cron 解析：5 段表达式（`* , - /`、范围、步长、星期 0-7）+ `@hourly/@daily/@weekly/@monthly/@yearly`
- 任务类型：cron 定时 / 事件触发（精确或 glob 匹配，`POST /api/events/{event}?idem=` 幂等键去重）/ 手动运行；支持 `dry_run` 试运行、暂停/恢复、执行记录（`routines`、`routine_runs` 表）
- 工具 `routine_create/list/delete/run`（自动绑定当前会话渠道）；后台 ticker 15s 扫描、并发上限 8、执行 5 分钟超时、结果可投递回渠道
- 管理 API：`GET/POST /api/routines`、`GET/PATCH/DELETE /api/routines/{id}`、`POST .../run`、`GET .../runs`、`POST .../pause|resume`

### 多 Bot 协作（`internal/bot/collab.go` + `internal/tool/collab.go`）
- `ask_bot` 工具：Bot 之间同步提问，被问 Bot 使用按 Bot 对隔离的会话（`collab:<from>:<conv>`）
- `Manager.GroupReply` 群聊：每个 Bot 依次看到用户消息与前面 Bot 的回复（含协作提示），会话键 `group:<groupID>`；`POST /api/group/chat` 最多 8 个 Bot

### OAuth 连接器（`internal/connector`）
- 配置 `connectors.<name>`：内置 `github` / `google` / `slack` / `notion` 端点与请求头，`generic` 可自定义 `auth_url`/`token_url`/`api_base`
- 授权码流程：`/api/oauth/{provider}/start|callback`（state 10 分钟；成功后 302 到 `/#connectors`）；`/api/oauth/providers|accounts`（断开）
- 令牌 AES-256-GCM 加密存 `oauth_accounts`（密钥由 `gateway.http.api_key` SHA-256 派生，附加数据=provider），过期前 60s 自动 refresh；按 GitHub login / Google email / Slack team / Notion workspace 生成账号名
- 工具 `connector_list`、`connector_request`（仅允许相对 path，禁止绝对 URL 与 `..`；自动附带 Bearer 与 provider 头）

### Bot 邮箱渠道（`internal/mailbot`）
- 手写 IMAP4 over TLS 客户端（`LOGIN` / `SELECT INBOX` / `UID SEARCH UNSEEN` / `UID FETCH BODY.PEEK[]` / `UID STORE \Seen`）轮询收信；MIME 解析（multipart/alternative、base64、quoted-printable、HTML 去标签、RFC2047 标题）
- 跳过自动邮件（`Auto-Submitted` / `Precedence: bulk|junk|list`）与自身地址；收件人地址映射到 `bots.<name>.email_address` 或 `gateway.email.bots`，`Inbound.BotName` 路由到对应 Bot；回复通过 `Re:` + `In-Reply-To` 线程化
- SMTP 发信（465 直连 TLS，其他端口 `smtp.SendMail`）；`email_send` 工具（默认需人工审批）

### 语音、图片与文档（`internal/llm/media.go`、`internal/media`、`internal/docgen`）
- OpenAI 兼容 `/audio/transcriptions`、`/audio/speech`、`/images/generations`；provider 新增 `stt_model` / `tts_model` / `tts_voice` / `image_model`
- Bot 工具 `image_generate`（保存到工作区）、`text_to_speech`、`read_document`、`create_document`；API `/api/media/transcribe|speech|image|parse`
- 纯标准库 `internal/docgen`：生成 txt/md/csv/json/html/xml/yaml/docx/xlsx/pptx/pdf，提取 docx/xlsx/pptx/pdf/html（zip+XML，PDF 采用 FlateDecode/Tj 提取）

### 模型路由与回退（`internal/bot/router.go`）
- 配置 `routing.rules[].match`（`keywords` / `has_tools` / `has_images` / `min_chars` / `max_chars`）+ `model`（`provider/model` 或 `provider`）及 `routing.fallbacks`
- agent loop 按「命中规则 → fallbacks → Bot 默认模型」顺序去重尝试，失败自动切换下一个候选

### 团队、套餐与配额
- 配置 `billing.plans`（`id/name/price_cents/monthly_tokens/max_seats/features`）与 `default_plan`；用户未单独设置配额时按 `users.plan` 计算月度额度
- 团队（`teams` / `team_members`）：拥有者管理成员（受 `max_seats` 限制，拥有者不可移除），团队 Token 池按成员用量汇总并在 `checkQuota` 中约束
- API：`GET /api/billing/plans`、`GET/POST /api/billing/subscription`（自选套餐，管理员可改他人）、`GET/POST /api/team`、`POST /api/team/members`、`DELETE /api/team/members/{id}`

### 模板市场与动态 Bot
- 模板（`bot_templates`）：`GET/POST /api/templates`、`GET/DELETE /api/templates/{id}`、`POST /api/templates/{id}/install`
- 安装时通过 `Manager.SetProvisioner` 在运行时创建 Bot（写入 `dynamic_bots`），重启后自动恢复；`slugify` 规范化名称，重名拒绝

### SSO（OIDC，`internal/sso`）
- `sso` 配置：Discovery、授权码交换、ID Token 验签（JWKS 缓存 10 分钟，RS256/PS256/ES256，拒绝 `alg=none`，校验 iss/exp/aud/nonce）、userinfo 回退
- 登录流程 `/api/auth/oidc/start|callback`（`mb_oidc_state` Cookie 校验 state，10 分钟有效）；`allowed_domains` 域名限制、`auto_provision` 自动建号（首个用户为 admin）、已有同邮箱密码账户自动关联 `oidc_sub`
- `GET /api/auth/providers` 暴露登录方式

### Web 控制台（React + Vite）与 PWA
- 控制台重写为独立前端工程 `web/`（React 19 + TypeScript + Vite + lucide-react），按页面拆分 `src/pages`、`src/components`，哈希路由与全局上下文，无外部 CDN 资源；构建产物 `web/dist` 通过 `//go:embed` 嵌入单二进制（`web/embed.go`），移除旧的 `internal/gateway/ui.html`
- 页面：登录/注册/初始化与 SSO 按钮、概览、对话（SSE 流式、图片压缩上传最多 4 张、麦克风录音转写、历史会话）、群聊、知识库、技能、例行任务（投递平台/频道、dry-run、运行记录）、人工审批（6 秒自动刷新）、媒体（图片生成 / TTS 语音合成 / STT 转写 / 文档解析）、连接器、模板市场、API Keys、用量与计费（SVG 柱状图）、团队与套餐、系统管理（用户/审计/指标）
- 视觉重设计（参考 Grok）：近黑画布与柔和环境光、炭灰圆角卡片、白色胶囊主按钮、分组可折叠侧边栏、斜杠圆环品牌标识；对话页改为居中的欢迎语 + 建议提示词、无气泡助手消息、悬浮圆角输入框（图片附栏 / 语音按钮 / 圆形发送键）；支持明暗主题切换（`localStorage` 记忆）、移动端抽屉导航、`Enter` 发送兼容中文输入法合成
- 服务端 SPA 服务：`handleUI` 提供 `assets` 长缓存、`index.html` no-store 与扩展名无关路径回退；CSP 增加 `media-src 'self' blob:`；JSON 请求体默认上限提升至 8 MiB（`max_body_bytes`），媒体文档解析单独放宽到 24 MiB
- PWA：`/manifest.webmanifest` 增加图标声明与 scope，新增 `/icon.svg` 品牌图标，前端注册 Service Worker
- 工具链：`Makefile` 新增 `web-deps` / `web-build` / `web-dev`；Docker 多阶段先由 Node 22 构建前端；CI 增加 Node 前端构建步骤；`.gitignore` / `.dockerignore` 忽略 `web/node_modules`；`scripts/smoke.py` 校验 SPA 首页、JS/CSS 构建产物、路由字符串与图标

### 数据与配置
- SQLite schema v1 → v2：`migrations` 拆分为 `migrationsV1` / `migrationsV2` 按版本事务迁移；`users` 新增 `team_id/oidc_sub/plan`，新增表 `approvals`、`skills`、`routines`、`routine_runs`、`oauth_accounts`、`bot_templates`、`teams`、`team_members`、`dynamic_bots`
- 配置新增：`routing`、`connectors`、`billing`、`sso`、`gateway.email`、`gateway.http.public_url`；provider `stt_model/tts_model/tts_voice/image_model`；bot `workspace/skills/connectors/email_address/ask_first/anti_jobs/allow_shell`；MCP server `url/transport/headers`（Streamable HTTP + SSE 响应支持）
- `cmd/magic-bot` 全面装配上述子系统（审批通知、routine runner/deliver、动态 Bot 恢复、媒体服务、SSO），版本号升至 0.5.0

### 测试与文档
- 新增单测：`approval`、`docgen`、`routine`（cron 与调度）、`skill`、`workspace`、`connector`、`mailbot`、`sso`（RSA 签名与验签）、`bot`（路由/协作/ask_bot）、`gateway/grok_api_test.go`（全部新路由）
- `scripts/smoke.py` 版本断言更新到 0.5.0；`config.example.json`、`README.md`、`SECURITY.md` 更新

## 0.4.0 — 商业版

### 数据层与账号体系
- 新增 `internal/store`：纯 Go SQLite（`modernc.org/sqlite`，WAL、foreign_keys、busy_timeout）与 schema 迁移；持久化用户、登录会话、API Key、用量事件、知识库、审计日志、会话消息
- 会话存储改为 SQLite 后端，启动时自动迁移旧 `data/sessions/*.json`；新增 `internal/auth`（PBKDF2-HMAC-SHA256 210k 次密码哈希、会话令牌、`mb_` API Key）
- 新增 `internal/gateway/auth_api.go`：注册/登录/登出/me、HttpOnly Cookie 会话、RBAC（admin/user）、首个账户自动管理员、注册开关、登录限流、Cookie 写操作同源校验（CSRF）、用户管理（禁用/角色/配额/改密，保护最后一个 active admin）、审计日志
- 个人 API Key：明文仅创建时返回一次、仅存哈希、支持 RPM 与月度 Token 限额、可撤销；鉴权优先级 静态 key → 用户 Key → Cookie → 首次引导
- 计费与配额：用量事件落库与成本计算（`pricing` 配置），用户月度配额与 Key 月度限额（超限 429），`/api/usage/summary`、`/api/usage/events`、`/api/pricing`
- 已登录用户的会话按用户命名空间隔离（`http:u<id>:<session>`）

### 知识库 RAG（`internal/kb`）
- 文档切片（800 rune / 120 重叠）、批量 embedding（provider `embedding_model`）、向量余弦检索；未配置或失败时自动回退关键词/汉字 bigram 检索
- `knowledge_search` 工具按 bot `knowledge_bases` 自动注入；完整管理 API（KB CRUD、文档上传 JSON/multipart、删除、检索测试）与权限控制

### OpenAI 兼容网关与多模态
- `GET /v1/models`、`POST /v1/chat/completions`：流式 SSE / 非流式、tools 透传、vision content parts、`temperature`/`top_p`/`max_tokens`/`response_format`，标准错误包络与上游错误映射，调用记账并受配额约束
- `llm.Message` 支持图片（OpenAI content parts）；新增 `/embeddings` 客户端与 `Embedder` 接口
- `/api/chat`、`/api/chat/stream` 支持 `images`（HttpOnly 接口与纯图消息）；Telegram 下载图片转视觉输入
- Bot 支持多 provider 路由：`Manager.AddProvider/ChatModel/Models/EmbeddingProvider`

### MCP 与内容安全、渲染
- 新增 `internal/mcp`：stdio JSON-RPC 2.0 客户端（initialize / tools/list / tools/call），`mcp_<server>_<tool>` 工具适配器，配置 `mcp_servers` 与 bot `mcp_servers`
- 新增 `safety.banned_words` 输入/输出过滤（不调模型、不落会话），`errs.Blocked` 与 `magicbot_moderation_blocked_total{stage}`
- 新增 `internal/format`：Telegram HTML 与 Slack mrkdwn 渲染；Telegram 回复优先 HTML 解析并回退纯文本

### 商业管理控制台
- 重写内嵌 `ui.html`：登录/首次初始化、对话（流式 + 历史会话）、知识库（文档/上传/检索）、API Keys（一次性明文展示）、用量与成本（图表、按模型/来源、明细、单价）、系统管理（用户、审计、指标）
- 原生 JS/SVG，无外部资源，兼容现有 CSP；`/api/stats`、`/metrics`、`/api/usage` 改为管理员接口，聊天/会话/知识库需登录

### 配置新增
- `providers.*.embedding_model`；`pricing.<model>`；`safety.banned_words`；`mcp_servers.<name>`
- bot：`knowledge_bases`、`mcp_servers`
- http：`allow_registration`、`session_ttl_hours`

### 测试与交付物
- 新增 `store`、`auth`、`kb`、`mcp`、`format`、`session` SQL 后端单测；新增网关账号/RBAC/CSRF/Key/配额/用量测试、`/v1` 网关测试、知识库 API 测试、Bot 多模态与审核测试
- `scripts/smoke.py` 扩展覆盖 0.4.0 全部链路（账号、CSRF、RBAC、API Key、知识库、`/v1` 流式/非流式、vision、审核、配额、用量报表、审计），版本断言更新为 0.4.0
- 更新 `README.md`、`SECURITY.md`、`config.example.json`

## 0.3.0 — 商用化加固版

### 可观测性
- 新增零依赖 Prometheus 指标库 `internal/metrics`（Counter/Gauge/Histogram），`/metrics` 暴露 Prometheus 文本格式（需鉴权），`/api/stats` 返回指标快照、版本、运行时长、goroutine 与内存
- 埋点：入站消息、回合结果、限流、panic、LLM 请求/耗时/token/重试、活跃回合、工具调用/耗时、HTTP 请求/耗时、`magicbot_build_info{version}`
- 新增 `/readyz`；`/healthz` 返回版本；支持 `-log-format json|text` 结构化日志与 `-check` 配置校验模式

### 商业化与成本控制
- Bot 输入长度限制（`max_input_chars`，默认 8000 rune）；上下文预算裁剪（`max_context_chars`，默认 32000 rune）
- 每日 token 配额（`daily_token_limit`，按本地日滚动），超限返回用户友好文案并计数
- 用量统计持久化到 `data/usage/<bot>.json`（请求/错误/prompt/completion/total/tool_calls/当日 token），`GET /api/usage` 查询
- 错误分类 `internal/errs`：Quota / InputTooLong / RateLimited / Unavailable / BadRequest，网关统一映射为用户文案与 HTTP 状态码，内部错误不外泄
- 失败回合包装为 `Unavailable` 错误并计入用量；无工具可用时忽略模型幻觉的 tool_calls

### 可靠性
- LLM 客户端弹性：`max_retries`（默认 2）指数退避 + 抖动，对 408/429/5xx 与网络错误重试，尊重 `Retry-After`；`max_concurrent` 并发信号量；请求取消即中断退避；流式在首包前重试；新增 `*APIError`
- 网关：`SetLimits` 全局并发回合上限（默认 32）与每用户限流（默认 30/min），`SetTurnTimeout` 单回合超时（默认 300s），分发 panic 恢复并计数，关闭时等待在途回合（最长 10s）
- 会话文件损坏时自动重命名为 `*.corrupt` 并重建空会话
- 工具执行默认 30s 超时（`Registry.SetTimeout`），超时返回明确错误并计入指标

### 安全
- HTTP 中间件：令牌桶限流（429 + `Retry-After`）、安全响应头（CSP/X-Frame-Options/nosniff/Referrer-Policy）、可选 CORS 白名单、请求体上限（默认 1 MiB，超限 413）、请求 ID、panic 恢复（500）、访问日志与指标
- API Key 使用常量时间比较；支持 `X-API-Key` 或 Bearer
- SSRF 防护：`NewSafeHTTPClient` 解析全部 IP 并校验（loopback/private/link-local/multicast/保留地址/NAT64/localhost），重定向最多 5 次逐跳复验，仅允许 http(s)；`web_fetch`/`web_search` 默认启用，可通过 `bot.allow_private_hosts` 显式放开
- 钉钉签名回调校验时间戳窗口（±1 小时，毫秒）拒绝重放；webhook 去重缓存改为 10 分钟 TTL + 过期清理
- 飞书 tenant token 失效（401 / code 99991663）自动清除并重试一次；验证 token 使用常量时间比较
- 启动时对不安全配置输出告警（无 api_key、非回环监听、无钉钉 secret、飞书无 token/encrypt）
- `Gateway.SetLimits` 每用户限流超限静默丢弃群消息，避免刷屏

### 平台增强
- 统一流式抽象 `streamEditor` + `editSink`（1200ms 节流、3800 rune 截断、Close 最终编辑、消息被删回退整段发送、多块补发）
- Slack：`chat.postMessage` + `chat.update` 流式更新（`stream` 默认 true）
- 飞书：`POST /open-apis/im/v1/messages` + `PATCH /open-apis/im/v1/messages/{id}` 流式更新（`stream` 默认 false）
- Telegram：429 自动重试（最多 2 次，上限 30s，遵循 `Retry-After` 与 ctx）；启动后注册 `/help` `/new` `/id` 命令菜单
- 内置工具新增 `calculator`（递归下降表达式求值：`+ - * / % ^`、括号、一元正负、科学计数、右结合乘方、深度 64、长度 500）

### 管理与 Web UI
- 会话 API：分页 `GET /api/sessions?limit=&offset=`；详情 `GET /api/sessions/{id}`（`message_count` + `messages`）；清空 `DELETE /api/sessions/{id}`
- Web 聊天页切换会话/Bot 时通过 API 回显历史消息

### 配置新增
- provider：`max_retries`、`max_concurrent`
- bot：`max_input_chars`、`max_context_chars`、`daily_token_limit`、`inject_time`、`allow_private_hosts`
- gateway：`max_concurrent_turns`、`user_rate_limit_per_minute`、`turn_timeout_seconds`
- http：`rate_limit_per_minute`、`rate_limit_burst`、`max_body_bytes`、`cors_origins`
- feishu / slack：`stream`

### 交付物
- `Dockerfile`（多阶段、非 root、alpine）、`docker-compose.yml`（只读根、tmpfs、healthcheck、仅回环端口）、`.dockerignore`
- `Makefile`（build/test/race/vet/fmt/check/run/smoke/docker/clean）
- `.github/workflows/ci.yml`（gofmt/vet/test -race/build/smoke）
- `deploy/magic-bot.service`（systemd 加固单元）
- `scripts/smoke.py`（真实二进制端到端冒烟）、`SECURITY.md`

## 0.2.0 — 功能补全

- LLM：tool calling 多轮循环、SSE 流式、`stream_options.include_usage`、tool_calls 分片聚合
- 工具系统：`Tool` 接口 + `Registry` + 白名单；内置 8 工具（web_search、web_fetch、current_time、remember、recall_memory、remind、list_reminders、cancel_reminder）
- Bot Agent 循环：多轮 tool loop、结果截断、按对话加锁、只持久化用户文本与最终回复
- 定时提醒调度器：JSON 原子持久化、到点投递
- 网关流式：Telegram 编辑式流式（节流/截断/被删重发/回退整段）
- HTTP API：`/api/chat/stream`（SSE）、`/api/bots`、`/api/sessions`、内嵌 Web 聊天页
- Webhook 平台：飞书（事件解密、token 缓存）、钉钉（签名 + sessionWebhook 回复）、Slack（签名校验、chat.postMessage）；共享 webhook 服务 + 去重
- 内嵌命令 `/help` `/new` `/id`

## 0.1.0 — 初始版本

- 零第三方依赖 Go 模块骨架：config（JSON + `${ENV}`）、OpenAI 兼容 LLM 客户端、JSON 会话持久化
- Bot 内核：人格、记忆注入、历史裁剪、按对话锁 + Manager 多 Bot 路由
- 网关：平台过滤、内置命令、Telegram 长轮询、HTTP JSON API、内嵌 Web 页
- 优雅退出与基础单测
