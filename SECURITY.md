# Security Policy

## 支持范围

当前维护版本：`0.5.x`。安全修复会优先合入最新版本。

## 部署安全基线

magic-bot 设计为在反向代理后运行的单实例服务，请至少满足：

1. **TLS 终止与可信代理**：服务本身只讲 HTTP。公网必须由 Nginx / Caddy / 云负载均衡终止 TLS 并转发到 `127.0.0.1:8765`（并透传 `X-Forwarded-Proto: https`，用于 Cookie `Secure` 属性），不要直接暴露明文端口。服务信任 `X-Forwarded-For`（首个合法地址）/`X-Real-IP` 作为客户端 IP（用于登录限流等），**反向代理必须覆盖写入这两个头并丢弃客户端自带值**，否则攻击者可伪造 IP 绕过基于 IP 的限流。
2. **关闭首次匿名引导**：首次启动且未配置账户时存在引导窗口。上线前请先完成管理员注册，或预先配置 `gateway.http.api_key` 并保持 `allow_registration=false`。
3. **账号与密码**：首个注册账户成为管理员；`allow_registration` 默认关闭，管理员可在控制台「用户管理」按需开启/关闭普通用户自助注册（通过 `PATCH /api/admin/settings` 持久化，优先级高于配置文件）。开启后请配合强密码策略、邮箱验证与用量配额；请使用强密码（最少 8 位，建议 12 位以上），控制台/管理 API 仅通过 HTTPS 暴露。建议配置 `gateway.email.smtp_host` 启用邮箱验证与找回密码，并为管理员开启 TOTP 两步验证；未配置 SMTP 时注册直接登录、找回密码/邮箱验证接口返回 501。
4. **API Key**：个人 Key 以 `mb_` 开头，明文只在创建时返回一次，数据库仅存 SHA-256 哈希。请将 Key 存放在密钥管理/环境变量中，按需设置 `rpm_limit` 与 `monthly_token_limit`，泄漏后立即撤销。
5. **监听地址**：`gateway.http.listen` 与 `gateway.webhook_listen` 保持回环或内网地址，仅通过反代暴露必要的回调路径（`/webhook/feishu`、`/webhook/dingtalk`、`/webhook/slack`）。
6. **平台验签**：钉钉配置 `secret`；飞书配置 `verification_token`（建议同时配置 `encrypt_key`）；Slack 配置 `signing_secret`。缺少验签配置会在启动时告警。
7. **权限与隔离**：以非 root 用户运行（Dockerfile 与 systemd 单元已内置加固：只读根文件系统、`NoNewPrivileges`、`ProtectSystem=strict` 等），仅 `data_dir` 可写。
8. **数据保护**：`data/` 内含 SQLite 数据库（账号密码哈希、会话历史、API Key 哈希、用量、知识库、审计日志、审批/技能/例行任务、加密的 OAuth 令牌、动态 Bot）、Bot 工作区（`data/workspaces/*`，可能包含 Bot 生成或下载的文件）、长期记忆与提醒。请限制目录权限并纳入加密备份；不要提交到版本库（`.gitignore` 已排除）。
9. **密钥管理**：配置中的 `api_key` / `app_secret` / `token`（含 `scim.token`）/ 连接器与 SSO 的 `client_secret` / Stripe `billing.payment.secret_key` 与 `webhook_secret` / 邮箱 `dkim_private_key` / SAML IdP 证书 / MCP `headers` 与 `env` 支持 `${ENV}` 占位，生产环境请用环境变量或密钥管理注入，不要把明文写进镜像或仓库。**OAuth 连接器令牌加密密钥由 `gateway.http.api_key` 经 SHA-256 派生**：请设置足够强度的随机 `api_key`；更换 `api_key` 会使已存令牌无法解密，需要重新连接。
10. **工作区与终端（高风险）**：`shell_exec` 在宿主机上以运行 magic-bot 的用户权限执行命令（`allow_shell: true` 时可用），默认命中 `ask_first` 需人工审批，但把 `ask_first` 设为 `[]` 或放行通配符会关闭这一保护。Linux 下安装 `bwrap` 或 `firejail` 后会自动以文件系统沙箱运行（只读根目录、仅工作区可写，`sandbox.mode`: `auto`/`bwrap`/`firejail`/`none`），Windows/macOS 无内置 OS 级沙箱；`browser_open` 的初始 URL 与重定向经安全客户端校验（默认拒绝私网/回环，除非 Bot 显式 `allow_private_hosts`），但无头浏览器渲染会在独立 profile 中执行页面脚本，页面自身发起的子资源请求不受该拦截，仅对可信页面使用渲染。强烈建议以非 root 用户运行并把服务放入容器；不要把敏感宿主机目录挂载进工作区。
11. **邮箱渠道**：仅使用 IMAP/SMTP 的 TLS 连接（993/465/587）；`gateway.email.password` 建议使用应用专用密码/授权码并通过环境变量注入。默认校验入站邮件 SPF/DKIM/DMARC 并以 `[mail-auth]` 前缀标注结果，`auth_policy: "reject"` 可丢弃 DMARC 未通过的邮件；出站可配置 DKIM 签名。认证结果仅作参考，邮件内容仍视为不可信外部输入。
12. **连接器与 SSO 回调**：生产环境请配置 `gateway.http.public_url`（外部可达的 HTTPS 源），确保 OAuth/SSO（含 SAML 的 EntityID / ACS URL）回调地址不会被 Host 头影响；在提供方后台登记精确的回调地址，并仅授予最小 `scopes`。SCIM 开启时必须设置高强度随机 `scim.token` 并仅经 HTTPS 暴露 `/scim/v2/*`。
13. **工作区文件 API**：`/api/workspaces/*` 会读写 Bot 工作区文件，已按 Bot 可见性/owner 校验并隐藏 `.browser` 内部目录；请勿把工作区指向包含敏感文件的目录。
14. **SMTP 账号邮件**：启用邮箱验证/找回密码时，请使用 TLS SMTP（465/587）与专用应用密码并通过环境变量注入；重置/验证链接经 `public_url` 生成，泄露即等同于临时凭据（重置 token 30 分钟、验证 token 24 小时有效且一次性消费）。

## 已实施的安全机制

- **账号与会话**：PBKDF2-HMAC-SHA256（210,000 次，随机盐）密码哈希；登录会话使用高熵随机令牌，服务端仅存 SHA-256 哈希；Cookie 为 `HttpOnly` + `SameSite=Lax`，HTTPS 下加 `Secure`；登录/注册按 IP 限流（20/min，突发 5）；登出即删除服务端会话；禁用账户无法登录。支持修改密码、会话列表/撤销/撤销其他/全部登出、TOTP 两步验证（RFC 6238，±1 时间窗，密钥存 `user_totp`）、邮箱验证与密码重置（一次性哈希 token，重置后撤销全部会话）；忘记密码接口按客户端 IP 限流且响应不暴露邮箱是否存在。
- **RBAC**：`admin` 与 `user` 角色分离；`/metrics`、`/api/stats`、`/api/usage`、`/api/admin/*` 仅管理员可用；套餐切换（`POST /api/billing/subscription`）与创建非默认套餐团队仅管理员/操作员可执行；普通用户只能访问自己的 API Key、用量与私有知识库；系统拒绝移除最后一个 active admin。
- **CSRF**：Cookie 认证的非 GET/HEAD/OPTIONS 请求校验 `Origin`/`Referer` 与 Host 同源，不匹配返回 403；叠加 `SameSite=Lax`。
- **API Key**：个人 Key 仅存哈希、常量时间比较静态密钥；支持独立 RPM 限流与月度 Token 上限；撤销立即生效。
- **计费与配额**：用户月度 Token 配额与 Key 月度限额，超限返回 429；用量事件记录用户/Key/模型/token/成本/结果/请求 ID，**聊天回合与 `/v1` 网关及媒体调用统一写入 `usage_events`**（例行任务归属任务 owner），配额与报表口径一致；所有敏感管理操作写审计日志（登录、注册、用户变更、Key 创建/撤销、知识库变更）。
- **HTTP**：令牌桶限流、请求体上限（默认 8 MiB，超限 413；媒体文档解析单独 24 MiB；知识库文档 4 MiB）、安全响应头（CSP，含 `img-src 'self' data:` 与 `media-src 'self' blob:`、X-Frame-Options、X-Content-Type-Options、Referrer-Policy）、可选 CORS 白名单、request id、panic 恢复、访问日志不记录请求体。控制台为嵌入的 React SPA（`web/dist`），静态资源带哈希长缓存，`index.html` 不缓存。
- **内容安全**：`safety.banned_words` 对输入与模型输出做过滤（输入命中不调用模型，输出命中不返回且不写入会话），并计入指标；`safety.prompt_injection` 对输入做中英文提示注入/越狱启发式检测（含零宽字符清理），`injection_action: "block"` 可直接拦截，默认 `warn` 仅记录指标；`safety.isolate_tool_output`（默认开启）把工具结果包裹在 `<untrusted_tool_output>` 边界内并在系统提示词中声明其为不可信数据。
- **输入与上下文**：单条输入长度上限、上下文预算裁剪、历史条数上限、图片数量（≤4）与单图大小（≤8 MiB）限制，仅接受 `data:image/*` 或 http(s) URL。
- **SSRF**：`web_fetch` / `web_search` 默认通过 `NewSafeHTTPClient` 发起请求，解析全部 IP 并拒绝回环、私网、链路本地（含云元数据地址）、多播、未指定、保留网段与 NAT64 地址；重定向最多 5 次且逐跳复验；仅允许 http(s)。
- **回调防重放**：钉钉时间戳窗口 ±1 小时；Slack `v0` 签名与 5 分钟时间窗；各平台 webhook 去重缓存 10 分钟 TTL。
- **错误隔离**：内部错误（LLM 报错、网络细节、panic、数据库/上游原文）不向终端用户暴露，返回分类后的友好文案；技能提炼、例行任务触发、媒体上游调用、OAuth 换取令牌与模板安装等失败仅记录服务端日志。`/v1` 网关返回 OpenAI 风格错误包络，同样不泄漏内部细节。
- **工具**：内置网络、记忆、提醒、计算、知识库检索、工作区文件、文档读写与可选 `shell_exec`；MCP 工具由管理员在配置中显式声明启动，执行受单次超时约束；`shell_exec` 在可用时通过 `bwrap`/`firejail` 沙箱运行。
- **人工审批（HITL）**：命中 `ask_first`（默认 `shell_exec`、`workspace_delete`、`email_send`、`mcp_*`）的工具调用会阻塞等待人工通过/拒绝，超时或取消默认拒绝（fail-closed）；`anti_jobs` 硬拒绝；审批请求/结果落库并写审计；每条审批记录 `requester`（`user:<id>` / `telegram:<uid>` / `slack:<channel>` / `conv:<id>`），非本地账号不会被合并成共享的 `user_id=0`；`GET /api/approvals` 对普通用户仅返回本人请求，`GET /api/approvals/{id}` 与 `POST /api/approvals/{id}/resolve` 校验请求者或管理员（越权 403）。
- **长期记忆隔离**：`remember` / `recall_memory` 与系统提示词中的记忆读取统一通过 `ResolveMemoryPath` 解析，按账号（`u<id>`）、平台用户（`<platform>-<user>`）或会话（`conv-<id>`）分文件存储，带哈希后缀防重名/穿越；不同租户之间不再共享 `<bot>.md`。
- **配置校验**：配置 JSON 解析启用 `DisallowUnknownFields` 并拒绝尾部多余数据，字段名拼写错误或类型不符在启动（`-check`）时直接报错，不会静默忽略。
- **工作区隔离**：`Resolve` 阻止 `..` 路径穿越、绝对路径与符号链接逃逸；文件写入/读取有大小上限；`shell_exec` 限时、限输出并限制工作目录在工作区内（进程系统权限层面见部署基线第 10 条，非操作系统级沙箱）。
- **连接器令牌**：OAuth `access_token` / `refresh_token` 使用 AES-256-GCM 加密后入库（附加数据为 provider 名，随机 nonce），API 不回传令牌、日志不打印令牌；`connector_request` 仅允许相对 path，拒绝绝对 URL 与 `..`，防止令牌被发送到任意外部主机；OAuth state 10 分钟有效且一次性消费。
- **SSO**：OIDC ID Token 强制验签（RS256/PS256/ES256，拒绝 `alg=none`），校验 iss/exp/aud/nonce；SAML 断言要求有效 XML 签名（RSA-SHA1/256/384/512，Reference 必须指向被签元素以防断言包装），校验 Conditions 时间窗、Audience、Issuer 与可选域名；登录 state 存放在 HttpOnly Cookie 并双重校验、一次性消费；`allowed_domains` 可限制可登录邮箱域名；`auto_provision=false` 时未知邮箱无法自动建号。
- **支付回调**：Stripe Webhook 校验 `Stripe-Signature`（HMAC-SHA256 over `t.payload`，5 分钟时间窗，常量时间比较），结算前校验 `payment_status=paid` 且金额与订单一致，重复回调幂等；发票退款仅管理员可调用并依赖 Stripe 支付记录。
- **SCIM**：`/scim/v2/*` 使用 Bearer Token（或 `X-API-Key`）常量时间比较，未启用时返回 501；删除用户为软禁用（`status=disabled`），不物理删除历史数据。
- **提醒与通知**：通知 Hub 按 `u<id>`/`operator` 分组，用户只能读取/标记自己的通知；提醒的列表、创建、取消校验归属（仅本人或管理员），控制台接口要求登录 Cookie 并受同源 CSRF 校验。
- **邮箱与媒体**：邮件收发仅 TLS；跳过自动邮件与自身地址防环；邮件正文截断、HTML 去标签；媒体上传/文档解析有大小与格式限制；`/api/media/*` 需要登录鉴权。
- **模板与动态 Bot**：模板安装仅管理员配置的 Provisioner 执行，Bot 名称经 `slugify` 规范化并拒绝重名；模板属于用户或公开可用，私有模板的读取/编辑/安装/删除均校验所有者或管理员；动态 Bot 记录 owner，`/api/bots` 对普通账号隐藏他人私有 Bot，聊天/重置与 `DELETE /api/bots/{name}` 校验归属，仅所有者或管理员可卸载；安装校验配额并限制普通账号动态 Bot 数量（上限 10 个）。
- **工作区（多租户）**：工作区文件 API 校验 Bot 可见性与 owner；路径经 `Resolve` 防穿越/符号链接逃逸；隐藏并禁止访问 `.browser`；单文件读写上限 2 MiB。
- **团队与计费**：团队邀请 token 仅存哈希、7 天有效、绑定邮箱并受席位/重复邀请限制；计费订单确认仅管理员可执行；团队 `token_quota` 按所选套餐 `monthly_tokens` 初始化，普通用户创建团队只能使用默认套餐；`users.team_id` 与 `team_members` 在同一事务内维护（`RemoveTeamMember` 同步清空）；模型单价覆盖仅管理员可改并优先用于网关记账。
- **存储**：SQLite 开启 WAL（文件库最多 8 个连接）、`foreign_keys`、`busy_timeout` 与 `_txlock=immediate`（写事务以 SQLite 自身串行化）；会话消息增量持久化，列表查询在 SQL 层分页/计数；密码/Key 哈希不参与 JSON 序列化输出。

## 不在威胁模型内 / 已知边界

- 邮箱验证/找回密码依赖外部 SMTP，未配置 SMTP 时这些能力关闭（接口返回 501）；TOTP 密钥明文存于本地 SQLite（依赖数据目录权限保护），不提供 WebAuthn/硬件密钥；SSO 支持 OIDC 与 SAML 2.0 SP（不含加密断言/Artifact 绑定），SCIM 仅覆盖 Users 与只读空 Groups；管理员被攻陷或 SSO 提供方被攻陷即等同于服务被攻陷。
- 无多副本/高可用：SQLite 本地单实例，文件系统权限与宿主机隔离是最后一道防线；多实例共享同一数据目录不受支持。
- 多租户隔离限于用户/团队的会话、Key、用量、长期记忆、审批记录、私有知识库、技能、例行任务（含事件触发与外部投递）、模板、动态 Bot、工作区 API 与 OAuth 账号；配置文件中的 Bot、模型路由、共享记忆文件（无身份上下文的调用）与静态 `api_key` 仍为全局共享，磁盘上的工作区/记忆目录权限与操作系统隔离仍是最后一道防线。
- 内容审核为关键词匹配，不是语义安全分类器；提示注入防护为启发式正则与输出隔离，不能保证拦截所有越狱/注入：`web_fetch` / `web_search` / 知识库 / 邮件 / MCP 工具返回的外部内容仍可能影响模型输出。
- MCP Server 以启动 magic-bot 的操作系统用户权限运行，请只接入可信 Server；MCP 工具调用默认纳入 `ask_first` 审批，但 MCP 连接的建立与工具发现不由审批拦截。
- 定时的任务/提醒与平台适配未做全量渗透测试；未对真实平台租户、真实模型、OAuth 提供方与 OIDC 提供方进行长期渗透测试/压测；上线前请按自身合规要求复核。
- 付费套餐默认走待支付订单 + 管理员确认；配置 `billing.payment`（Stripe）后可在线支付，但暂无支付宝/微信支付、自动续费与第三方税务开票，团队/套餐配额用于成本治理而非强计费安全边界。
- 数据层为单实例 SQLite，暂无 PostgreSQL 适配器；多实例水平扩展不在当前实现范围内。
- `browser_open` 仅发起 GET，不执行页面 JavaScript；工作区/网页内容、邮件内容与文档解析结果均视为不可信外部输入，可能影响模型输出。
- `bot.allow_private_hosts` 开启后会降低 SSRF 防护强度，仅在受控内网环境使用；`gateway.http.cors_origins` 请只列可信来源。

## 报告漏洞

请通过仓库 Issue 或维护者公开联系方式私下报告（不要在公开 Issue 中附带利用细节或真实凭据）。请提供：受影响版本、复现步骤、影响评估与（如有）修复建议。我们会在确认后尽快给出修复与披露安排。
