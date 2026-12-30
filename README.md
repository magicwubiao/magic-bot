# magic-bot

一个纯 Go（无 cgo，仅一个纯 Go SQLite 驱动依赖）的多渠道 AI Bot 与商业网关：把有人格、有工具、有长期记忆的助手接到 Telegram、飞书、钉钉、Slack、Web 控制台、HTTP API 与 **OpenAI 兼容的 `/v1` 接口** 上，并内置账号体系、API Key、计费配额、知识库 RAG、MCP 工具与内容审核。

它是从 [go-magic](https://github.com/magicwubiao/go-magic) 的 Bot 能力中拆出来的独立项目：不搬运 go-magic 的 agent / cortex / skills 体系，只保留精简的 agent loop + 工具系统 + 多平台网关，并按可上线商用的标准补齐数据、计费、安全与管理面。

当前版本：**0.5.0**（含 0.5.1 未发布补齐：安全隔离、账号安全/2FA/邮箱验证、团队邀请/计费订单/单价覆盖、OpenAI 网关全端点、渠道多模态、工作区控制台等；对齐 Grok Bot 能力：工作区/浏览器/终端、Routines、Skills、人工审批、OAuth 连接器、Bot 邮箱、语音与文档、模型路由、团队/套餐、模板市场、SSO、PWA；变更见 [CHANGELOG.md](CHANGELOG.md)，安全说明见 [SECURITY.md](SECURITY.md)）。

## 特性

- **Agent 循环**：OpenAI 兼容接口（DeepSeek / OpenAI / Ollama / vLLM / 硅基流动…），tool calling 多轮循环、流式输出、`temperature`/`top_p`/`max_tokens`/`response_format` 参数透传
- **内置工具**（按 Bot 白名单裁剪，单次执行默认 30s 超时）
  - `web_search` 联网搜索（DuckDuckGo）· `web_fetch` 抓取网页并转纯文本
  - `current_time` · `calculator` 数学表达式求值 · `remember` / `recall_memory` 长期记忆（按账号 / 平台用户 / 会话隔离存储，不同用户之间不共享）· `remind` / `list_reminders` / `cancel_reminder` 定时提醒
  - `knowledge_search` 知识库检索（配置了 `knowledge_bases` 的 Bot 自动获得）
  - **MCP 工具**：stdio JSON-RPC 2.0 与 **Streamable HTTP**（含 SSE 响应）两种传输，工具以 `mcp_<server>_<tool>` 暴露给模型
- **0.5.0 新增能力**
  - **云端工作区**：每个 Bot 独立持久目录（`workspace`），`workspace_list/read/write/delete`、HTTP 工作区文件 API 与控制台页面、`shell_exec`（Windows `cmd /C` / 其他 `/bin/sh -c`，默认 30s 超时、64KB 输出上限，可用 `allow_shell` 关闭）、`browser_open`（GET 导航 + cookie 持久化）
  - **人工审批（HITL）**：`ask_first` 工具模式命中后同步阻塞等待裁决（默认 120s 超时=拒绝），`anti_jobs` 硬拒绝；审批落库 `approvals`、推送 IM 通知、控制台/API 处理
  - **Skills**：可复用流程说明保存到 SQLite 并注入系统提示词（`skills`，支持 `*` 全部），机器人可用 `skill_list/read/save`，`POST /api/skills/record` 从会话自动提炼
  - **Routines（例行任务）**：5 段 cron / `@daily` 等宏 / 事件触发（`POST /api/events/<event>`，支持通配符与 `idem` 幂等键），试运行、执行记录、暂停恢复；`routine_create/list/delete/run` 工具
  - **多 Bot 协作**：`ask_bot` 工具（会话按 Bot 对隔离）、`POST /api/group/chat` 群聊（各 Bot 依次看到上下文，最多 8 个）
  - **OAuth 连接器**：GitHub / Google / Slack / Notion / 自定义（`connectors`），令牌 AES-256-GCM 加密存储并按需刷新，`connector_list` / `connector_request` 工具，控制台一键连接
  - **Bot 邮箱**：IMAP over TLS 收信、SMTP 发信（465 直连 TLS / 587 STARTTLS），多邮箱按收件人地址路由到不同 Bot，`email_send` 工具（默认需审批）
  - **语音与文档**：`/api/media/transcribe|speech|image|parse` 与 Bot 工具 `image_generate`、`text_to_speech`、`read_document`、`create_document`；纯 Go 生成/解析 docx/xlsx/pptx/pdf（无需 Office 依赖）
  - **模型路由与回退**：按关键词/长短/工具/图片条件选择模型，可配 fallback 链，主模型失败自动切换下一个候选
  - **团队与订阅**：`billing.plans` 套餐（Token 池、席位数），团队共享月度配额（创建时按默认套餐初始化 `token_quota`，普通用户不可自选高级套餐）；套餐变更仅管理员可执行（订单由管理员确认收款后生效）、成员席位管理、团队用量统计
  - **模板市场**：发布/搜索/编辑/安装 Bot 模板（公开/私有控制），安装即运行时创建 Bot 并持久化（`dynamic_bots`），重启后自动恢复；可卸载动态 Bot
  - **SSO（OIDC）**：Discovery + 授权码流程 + JWKS 验签（RS256/PS256/ES256，拒绝 `alg=none`），校验 iss/exp/aud/nonce，域名白名单、自动建号/角色、已有邮箱自动关联
  - **PWA**：`/manifest.webmanifest`、`/sw.js`，控制台可安装为独立应用
- **多渠道**
  - Telegram：长轮询、编辑式流式、长文分段、群聊 @ 触发、白名单、命令菜单、429 重试、图片消息转视觉输入、Markdown → Telegram HTML
  - 飞书：共享 Webhook、签名/解密、编辑式流式、tenant token 自动刷新
  - 钉钉：HMAC 签名 + 时间戳窗口、msgId 去重、`sessionWebhook` 回复
  - Slack：签名校验、`chat.postMessage` / `chat.update` 流式、Markdown → mrkdwn
  - 邮箱：IMAP/SMTP 多 Bot 路由（见上）
  - HTTP JSON API + **React 商业控制台**（独立工程 `web/`：React 19 + TypeScript + Vite，视觉参考 Grok 的深色设计，支持明暗主题与移动端抽屉导航，构建产物 `web/dist` 嵌入二进制；含登录/SSO 入口、概览、对话（流式、图片上传、语音输入、建议提示词）、群聊、知识库、技能、例行任务、人工审批（自动刷新）、媒体（图片生成/语音合成/语音转写/文档解析）、连接器、模板市场、API Keys、用量与计费、团队与套餐、用户与审计管理；响应式与 PWA）
- **多模态**：OpenAI content parts 图片输入；`/api/chat`、`/v1/chat/completions`、Telegram 图片均支持（≤4 张，≤8 MiB，`data:image/*` 或 http(s)）；另支持语音转写/合成、图片生成与文档解析生成
- **OpenAI 兼容网关**：`GET /v1/models`、`POST /v1/chat/completions`（流式/非流式、tools、vision、response_format），可直接接入 OpenAI SDK、Cherry Studio、Dify 等客户端
- **账号与权限**：邮箱 + 密码注册/登录（PBKDF2-HMAC-SHA256 210k 次）、HttpOnly Cookie 会话、`admin`/`user` 角色、首个账户自动成为管理员、关闭/开放注册开关、登录限流、Cookie 写操作同源校验（CSRF）、用户禁用；可选 OIDC SSO 登录
- **API Key 与计费**
  - 个人 API Key（`mb_` 前缀，仅存 SHA-256 哈希，明文只在创建时返回一次），可设 RPM 与月度 Token 上限，可随时撤销
  - 用量事件落库（用户 / Key / Bot / 模型 / token / 成本 / 结果 / 延迟 / 请求 ID），按模型单价计算微美元成本
  - 用户月度 Token 配额（未单独设置时按套餐额度）+ 团队共享池 + Key 月度限额，超限返回 429；`/api/usage/summary` 汇总用量、按模型/来源拆分与每日趋势
  - 审计日志：登录、注册、用户变更、API Key 创建/撤销、知识库变更、审批/技能/例行任务/模板/订阅/团队/OAuth 操作
- **知识库 RAG**：文档切片（800 rune / 120 重叠）、向量化（配了 `embedding_model` 时调 `/embeddings`，否则自动回退关键词检索）、向量余弦 + 关键词混合检索、`knowledge_search` 工具、完整管理 API
- **内容安全**：输入/输出 banned words 过滤（命中即拦截，不调用模型、不落会话）、`errs.Blocked` 统一映射、`magicbot_moderation_blocked_total{stage}` 指标
- **可靠性与可观测性**：LLM 重试退避/并发上限、网关并发与限流、Prometheus `/metrics`（需管理员）、`/healthz`、`/readyz`、`/api/stats`、结构化日志、`-check` 配置校验
- **持久化**：SQLite（WAL 多连接，最多 8 个连接、写事务 `_txlock=immediate`，`data/magic-bot.db`，schema v4，自动从 v1/v2/v3 迁移）存账号、会话、Key、用量、知识库、审计、审批、技能、例行任务与执行记录、OAuth 账号（加密令牌）、模板、团队、动态 Bot；启动时自动迁移旧 `data/sessions/*.json`；记忆/提醒仍为文件持久化（记忆按身份分文件，见上）
- **Web 安全**：安全响应头（CSP/X-Frame-Options/nosniff/Referrer-Policy）、可选 CORS 白名单、请求体上限、请求 ID、常量时间密钥比较、SSRF 防护（解析全部 IP 并逐跳复验重定向）、登录与接口限流、连接器令牌加密、OIDC 验签与状态/nonce 校验

## 快速开始

```bash
cp config.example.json config.json        # 填 base_url / model，密钥支持 ${ENV} 占位
cd web && npm install && npm run build && cd ..   # 构建 React 控制台（仓库已带 web/dist，改前端后再执行）
go build -o bin/magic-bot ./cmd/magic-bot
./bin/magic-bot -config config.json       # 浏览器访问 http://127.0.0.1:8765/
```

前端开发模式：先启动 `./bin/magic-bot -config config.json`，再在 `web/` 执行 `npm run dev`（Vite 5173 端口代理 `/api`、`/v1`、`/metrics` 到 `127.0.0.1:8765`）。

首次打开控制台会用「初始化管理员账户」引导你创建第一个管理员；之后所有 `/api/*`、`/metrics`、`/v1/*` 都需要登录 Cookie、个人 API Key 或配置的静态 `api_key`。也可以继续只配置 `gateway.http.api_key` 作为兼容的单密钥模式（此时 `/api/auth/me` 前无用户时仍可匿名引导）。

```bash
./bin/magic-bot -config config.json -check            # 只校验配置后退出
./bin/magic-bot -config config.json -log-format json  # JSON 结构化日志
```

```bash
# 1) 初始化管理员（返回 Set-Cookie: mb_session=...）
curl -i http://127.0.0.1:8765/api/auth/register -H 'Content-Type: application/json' \
  -d '{"email":"admin@example.com","password":"password123","name":"Admin"}'

# 2) 用 Cookie 创建个人 API Key（明文只返回这次）
curl -s http://127.0.0.1:8765/api/keys -H 'Content-Type: application/json' \
  -b cookies.txt -d '{"name":"ci","rpm_limit":0,"monthly_token_limit":0}'
# → {"key":{...},"api_key":"mb_..."}

# 3) 普通对话（含图片）
curl -s http://127.0.0.1:8765/api/chat -H 'Authorization: Bearer mb_...' -H 'Content-Type: application/json' \
  -d '{"session_id":"demo","text":"现在几点？"}'

# 4) OpenAI 兼容网关
curl -s http://127.0.0.1:8765/v1/chat/completions -H 'Authorization: Bearer mb_...' -H 'Content-Type: application/json' \
  -d '{"model":"deepseek-chat","messages":[{"role":"user","content":"你好"}]}'
curl -s http://127.0.0.1:8765/v1/models -H 'Authorization: Bearer mb_...'
```

## 配置说明

### 顶层与渠道

| 字段 | 说明 |
|---|---|
| `data_dir` | 运行数据目录（默认 `data`，相对配置文件所在目录）；SQLite 位于 `<data_dir>/magic-bot.db` |
| `default_bot` | 渠道未指定 Bot 时使用；只有一个 Bot 时可省略 |
| `providers.<name>` | `type`（仅 `openai`）· `base_url` · `api_key`（`${ENV}`）· `model` · `timeout_seconds` · `max_retries`（默认 2，0–10）· `max_concurrent`（默认 16，负=不限）· `embedding_model`（可选，配置后知识库启用向量检索，否则关键词回退）· `stt_model` / `tts_model` / `tts_voice` / `image_model`（可选，配置后开放语音转写、语音合成、图片生成与 `/api/media/*`） |
| `bots.<name>` | `provider` 必填；`model` 默认继承 provider；`system_prompt`；`max_history`（默认 40 条）；`max_tool_rounds`（默认 6）；`memory_file`；`tools`（白名单，空=全部，`["none"]`=禁用）；`knowledge_bases`（知识库名称列表）；`mcp_servers`（MCP Server 名称列表）；`max_input_chars`（默认 8000，负=不限）；`max_context_chars`（默认 32000，负=不限）；`daily_token_limit`（默认 0=不限）；`inject_time`（默认 true）；`allow_private_hosts`（默认 false）；`workspace`（工作区目录，默认 `<data_dir>/workspaces/<bot>`）；`skills`（技能名列表或 `["*"]`）；`connectors`（可用连接器名列表，仅作为提示注入）；`email_address`（邮箱渠道下该 Bot 的收件地址）；`ask_first`（需人工审批的工具模式，未配置时默认 `["shell_exec","workspace_delete","email_send"]`；显式 `[]` 关闭）；`anti_jobs`（硬拒绝的工具模式）；`allow_shell`（默认 true） |
| `routing` | `rules`：`[{"match":{"keywords":[],"has_tools":true,"has_images":false,"min_chars":0,"max_chars":0},"model":"<provider>/<model> 或 <provider>"}]`；`fallbacks`：模型 spec 列表。命中规则顺序尝试，其后 fallbacks，最后 Bot 默认模型；失败自动切换下一个候选 |
| `connectors.<name>` | `kind`（`github` / `google` / `slack` / `notion` / `generic`）· `client_id` · `client_secret` · `auth_url` / `token_url` / `api_base`（generic 必填）· `scopes` · `redirect_url`。默认端点按 kind 自动填充；回调地址默认 `<public_url>/api/oauth/<name>/callback` |
| `billing` | `default_plan`（默认 `free`）· `plans`：`[{"id","name","price_cents","monthly_tokens","max_seats","features":[]}]`。用户未单独设配额时按套餐额度限制；团队共享 `monthly_tokens` 池并按 `max_seats` 限制成员数 |
| `sso` | `enabled` · `issuer`（发现文档根地址）· `client_id` · `client_secret` · `redirect_url` · `scopes`（默认 `["openid","email","profile"]`）· `auto_provision`（默认 true：首次 SSO 登录自动建号；设为 false 时仅允许已存在邮箱登录）· `default_role`（默认 `user`）· `allowed_domains`（邮箱域名白名单，支持 `@example.com`）· `label` |
| `pricing.<model>` | `prompt_per_million` / `completion_per_million`（美元 / 百万 token），用于 `/v1` 网关调用成本记账 |
| `safety.banned_words` | 输入/输出敏感词列表（不区分大小写，命中即拦截；支持 `${ENV}`） |
| `mcp_servers.<name>` | stdio：`command` 必填 · `args` · `env`；HTTP：`url` 必填 · `headers` · `transport`（`http`，见示例）。`${ENV}` 均可展开 |
| `gateway.max_concurrent_turns` | 全局并发回合上限（默认 32；负=不限） |
| `gateway.user_rate_limit_per_minute` | 每个平台用户每分钟消息上限（默认 30） |
| `gateway.turn_timeout_seconds` | 单回合超时（默认 300） |
| `gateway.telegram` | `token` · `allow_groups` · `allowed_users` · `stream`（默认 true）· `bot` |
| `gateway.http` | `listen`（默认 `127.0.0.1:8765`）· `api_key`（可选静态密钥，也用于派生连接器令牌加密密钥）· `enable_ui` · `bot` · `rate_limit_per_minute`（默认 120）· `rate_limit_burst`（默认 30）· `max_body_bytes`（JSON 请求体上限，默认 8 MiB，供对话内联图片使用）· `cors_origins` · `allow_registration`（首个管理员之后的注册开关，默认 false）· `session_ttl_hours`（登录会话有效期，默认 168，上限 2160）· `public_url`（外部访问源，用于生成 OAuth/SSO 回调；留空按请求 Host 推导） |
| `gateway.feishu` | `app_id` · `app_secret` · `verification_token` · `encrypt_key` · `allowed_users`（open_id）· `stream`（默认 false）· `bot` |
| `gateway.dingtalk` | `secret`（校验回调签名，可选）· `bot` |
| `gateway.slack` | `bot_token` · `signing_secret` · `allowed_users` · `stream`（默认 true）· `bot` |
| `gateway.email` | `enabled` · `imap_host` · `imap_port`（默认 993，TLS）· `smtp_host` · `smtp_port`（默认 587；465 走直连 TLS）· `username` · `password` · `from_name` · `poll_seconds`（默认 30）· `bots`（`{"bot名":"地址"}`，也可用 `bots.<name>.email_address`）；收件人地址决定由哪个 Bot 回复 |
| `gateway.webhook_listen` | Webhook 共享监听地址，默认 `127.0.0.1:8766`；回调路径：`/webhook/feishu`、`/webhook/dingtalk`、`/webhook/slack` |

### MCP 工具接入示例

```json
{
  "mcp_servers": {
    "filesystem": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/srv/data"],
      "env": {}
    }
  },
  "bots": {
    "assistant": {
      "provider": "deepseek",
      "mcp_servers": ["filesystem"],
      "knowledge_bases": ["handbook"]
    }
  }
}
```

通过 stdio 启动 MCP Server（协议版本 `2024-11-05`），自动完成 `initialize` → `tools/list` → `tools/call`；工具名形如 `mcp_filesystem_read_file`（超过 64 字符自动截断并加哈希后缀）。Server 启动失败只记录错误日志，不影响主进程启动。

### 知识库检索说明

- 配置了 provider 的 `embedding_model`（且该 provider 客户端支持 `/embeddings`）时，文档入库会分批（32 块/批）embedding 并存储向量；查询时使用余弦相似度（`mode=vector`）。
- 未配置 embedding、向量化失败或向量维度不匹配时，自动回退到关键词/汉字 bigram 覆盖率检索（`mode=keyword`），文档仍可检索。
- 切片：按行/段落聚合，单块上限 800 rune、重叠 120 rune，超长行硬切；单文档最多 600 块，上传上限 4 MiB，仅接受纯文本（拒绝含 NUL 的二进制）。
- 权限：管理员可见全部知识库；普通用户只能看到/操作自己的与公共（owner=0）知识库。

### 各平台接入要点

- **Telegram**：找 @BotFather 拿 token；群里默认只在 @机器人、回复机器人消息、或 `/命令@机器人` 时响应。启动后注册 `/help`、`/new`、`/id` 命令菜单。支持图片消息（下载最大尺寸图片转视觉输入），回复优先使用 HTML 解析模式并自动回退纯文本。
- **飞书**：开发者后台建应用 → 事件订阅选「请求地址」填 `https://<你的域名>/webhook/feishu` → 订阅 `im.message.receive_v1` → 开机器人能力并申请 `im:message:send_as_bot` 权限。配置了 Encrypt Key 会自动解密。
- **钉钉**：回调地址填 `https://<你的域名>/webhook/dingtalk`。回复走 `sessionWebhook`（约 1~2 小时有效）。配置 `secret` 后校验签名与时间戳（±1 小时）。
- **Slack**：Event Subscriptions 填 `https://<你的域名>/webhook/slack`，订阅 `app_mention` 与 `message.im`；需要 `chat:write` 权限。回复文本转换为 Slack mrkdwn。

## HTTP API

### 对话与会话

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/chat` | `{"session_id","text","bot?","images":["data:image/... 或 https://..."]}` → `{"reply"}` |
| POST | `/api/chat/stream` | 同上，SSE：`data: {"delta":...}` / `{"done":true,"reply":...}` / `{"error":...}` |
| POST | `/api/reset` | `{"session_id","bot?"}` → `{"ok":true}` |
| GET | `/api/bots` | Bot 列表（模型、工具、是否默认） |
| GET | `/api/sessions?bot=&limit=&offset=&all=` | 分页会话摘要；登录用户仅返回自己的会话，管理员 `all=1` 可查看全部 |
| GET | `/api/sessions/{id}?bot=` | 会话详情：`{"id","updated_at","message_count","messages":[...]}`（越权访问返回 403） |
| DELETE | `/api/sessions/{id}?bot=` | 清空会话历史（仅本人或管理员） |

已登录用户的会话按用户隔离（`http:u<id>:<session>`）：聊天、清空、列表与详情均只作用于本人命名空间，无法读取或删除其他用户及平台渠道（Telegram/Slack 等）的会话；管理员账号可显式携带 `all=1` 查看全部。

### 账号、Key 与计费

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/auth/register` | `{"email","password","name?"}`；首个账户成为 admin；后续需 `allow_registration`，否则 403；返回 201 + 会话 Cookie；配置 SMTP 时需先验证邮箱（返回 `verification_required:true`，不发会话） |
| POST | `/api/auth/login` | `{"email","password","totp?"}` → 200 + Cookie；失败 401；禁用账户或邮箱未验证 403；已启用 2FA 但缺少验证码 401 `{"totp_required":true}` |
| POST | `/api/auth/logout` | 注销当前会话并清除 Cookie |
| GET | `/api/auth/me` | 当前身份、来源（`cookie`/`api_key`/`static`）、`has_users`、`open_registration`、`email_verified`、`email_verification_required`、`totp_enabled`、版本 |
| POST | `/api/auth/forgot-password` | `{"email"}` 发送重置链接（30 分钟有效；需配置 `gateway.email.smtp_host`，否则 501；响应不暴露邮箱是否存在） |
| POST | `/api/auth/reset-password` | `{"token","password"}` 重置密码并撤销全部会话 |
| POST | `/api/auth/verify-email` · `/api/auth/resend-verification` | 校验邮箱验证 token（24 小时有效）/ 重发验证邮件（需登录） |
| POST | `/api/auth/change-password` | `{"current_password","new_password"}` 修改密码，保留当前会话并撤销其他会话 |
| GET | `/api/auth/sessions` | 列出当前账号的活动会话（`id/created_at/expires_at/current`） |
| DELETE | `/api/auth/sessions/{id}` · `/api/auth/sessions/others` | 按前缀撤销指定会话 / 撤销其他会话 |
| POST | `/api/auth/logout-all` | 退出所有设备 |
| GET | `/api/auth/2fa` | 两步验证状态 `{"enabled","pending"}` |
| POST | `/api/auth/2fa/setup` · `/enable` · `/disable` | 生成 TOTP 密钥与 `otpauth_url` / `{"code"}` 启用 / `{"password","code?"}` 关闭 |
| GET/POST | `/api/keys` | 列出 / 创建个人 API Key（POST 返回明文 `api_key`，仅此一次） |
| DELETE | `/api/keys/{id}` | 撤销 Key（admin 可撤销任意用户的 Key） |
| GET | `/api/usage/summary?days=&all=1` | 用量汇总（totals / daily / by_model / by_bot / monthly_tokens / monthly_token_quota；admin 加 `all=1` 查看全部） |
| GET | `/api/usage/events?limit=&all=1` | 最近用量事件 |
| GET | `/api/pricing` | 配置的模型单价与数据库覆盖项 `{"pricing","overrides"}` |
| PUT/PATCH/DELETE | `/api/pricing/{model}` | 管理员设置/更新/删除模型单价覆盖 `{"prompt_per_million","completion_per_million"}`（网关记账优先使用） |
| GET/POST | `/api/billing/orders` | 我的订单（管理员 `all=1` 查看全部）/ 下单 `{"plan"}`（免费套餐立即生效，付费套餐创建 pending 订单） |
| GET/DELETE | `/api/billing/orders/{id}` | 订单详情 / 取消待支付订单 |
| POST | `/api/billing/orders/{id}/confirm` | 管理员确认收款并生效套餐 |
| GET/POST | `/api/admin/users` | 用户列表 / 创建用户（`email,password,name,role,monthly_token_quota`） |
| PATCH/DELETE | `/api/admin/users/{id}` | 修改 `name/role/status/monthly_token_quota/password`；DELETE 等价禁用；不允许移除最后一个 active admin |
| GET | `/api/admin/audit?limit=&offset=` | 审计日志 |
| GET | `/api/stats` | 版本、运行时长、goroutine、内存、指标快照、Bot 数、进程内用量（admin） |
| GET | `/api/usage` | Bot 进程内用量统计（admin） |
| GET | `/metrics` | Prometheus 文本指标（admin） |
| GET | `/healthz` · `/readyz` | 健康/就绪检查（无需鉴权） |
| GET | `/` | React 商业控制台（`enable_ui`，嵌入 `web/dist`，含 PWA manifest/Service Worker/图标） |

### 新能力 API（0.5.0）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/approvals?status=&limit=` | 审批列表（`pending` / `approved` / `rejected` / `expired`）；管理员可见全部，普通用户仅返回自己发起的请求 |
| GET | `/api/approvals/{id}` | 审批详情 |
| POST | `/api/approvals/{id}/resolve` | `{"approve":true/false,"reason"}` 裁决并唤醒等待中的回合；仅审批请求者或管理员可裁决，越权/非 pending 返回 403/409 |
| GET/POST | `/api/skills` | 列出 / 新建（同名更新）技能：`{"name","description","content"}` |
| GET/PATCH/DELETE | `/api/skills/{id}` | 详情 / 修改 `description/content/enabled` / 删除 |
| POST | `/api/skills/record` | `{"session_id","bot?","name?"}` 用模型从会话提炼技能 |
| GET/POST | `/api/routines` | 列出 / 创建 `{"name","prompt","cron?","event?","bot?","platform?","channel_id?","dry_run?","enabled?"}` |
| GET/PATCH/DELETE | `/api/routines/{id}` | 详情（含最近运行）/ 修改 / 删除 |
| POST | `/api/routines/{id}/run` | 立即执行（`{"dry_run":true}` 可试运行） |
| GET | `/api/routines/{id}/runs?limit=` | 执行记录 |
| POST | `/api/routines/{id}/pause` · `/resume` | 暂停 / 恢复 |
| POST | `/api/events/{event}?idem=` | 触发事件型例行任务（`{{event}}`/`{{payload}}` 替换为事件名与请求体），返回 `{"event","matched"}` |
| GET | `/api/oauth/providers` | 已配置连接器与当前用户已连接账号 |
| GET | `/api/oauth/accounts` · DELETE `/api/oauth/accounts/{id}` | 已连接账号 / 断开 |
| GET | `/api/oauth/{provider}/start` · `/callback` | 发起 OAuth 授权（302 到提供方）与回调（成功后 302 到 `/#connectors`） |
| POST | `/api/group/chat` | `{"group_id?","bots":["a","b"],"message"}` → `{"reply"}`（最多 8 个 Bot，顺序发言并共享上下文） |
| POST | `/api/media/transcribe` | 语音转文字：multipart `file`（可选 `bot` 字段）或 JSON `{"filename","audio_base64","bot?"}` |
| POST | `/api/media/speech` | `{"text","voice?","bot?","format?"}` → 默认原始音频；`format=json` 返回 `{"mime","audio_base64","data_url"}` |
| POST | `/api/media/image` | `{"prompt","size?","bot?"}` → 生成图片（base64 与 MIME） |
| POST | `/api/media/parse` | JSON `{"filename","content_base64"|"data_base64"|"data_url","bot?"}` 或 multipart `file` → 解析 docx/xlsx/pptx/pdf/html 文本 |
| GET | `/api/billing/plans` | 套餐列表与 `default_plan` |
| GET/POST | `/api/billing/subscription` | 查询当前套餐与本月用量 / 管理员切换套餐 `{"plan"}`（可加 `user_id` 改他人；普通用户返回 403，请通过订单流程） |
| GET/POST | `/api/team` | 我的团队（含成员与本月用量）/ 创建团队 `{"name","plan?"}`（普通用户只能使用默认/免费套餐，指定其他套餐返回 403；`token_quota` 按套餐 `monthly_tokens` 初始化） |
| POST | `/api/team/members` · DELETE `/api/team/members/{user_id}` | 添加成员 `{"email","role?","plan"}`（受 `max_seats` 限制）/ 移除成员（拥有者不可移除） |
| GET/POST | `/api/team/invites` | 团队拥有者/管理员：邀请列表（含 `pending` 计数）/ 创建邀请 `{"email","role?"}`（返回 `invite`、`invite_url`、`email_sent`；7 天有效） |
| DELETE | `/api/team/invites/{id}` | 撤销待接受的邀请 |
| POST | `/api/team/invites/accept` | `{"token"}` 接受邀请（校验邮箱匹配、团队冲突与席位上限，加入后使用团队套餐） |
| GET/POST | `/api/templates` | 模板列表（支持 `?q=&category=&sort=installs|newest|name&mine=1`，返回 `templates/total/categories`）/ 发布模板 `{"name","prompt","description","category","tools","skills","model","public"}` |
| GET/PUT/PATCH/DELETE | `/api/templates/{id}` | 模板详情 / 编辑（部分字段，spec 合并；仅所有者或管理员）/ 删除（私有模板仅所有者/管理员可见） |
| POST | `/api/templates/{id}/install` | `{"name?"}` 安装为运行时 Bot（持久化到 `dynamic_bots`，重启恢复；私有模板仅所有者/管理员可安装） |
| GET/DELETE | `/api/bots/{name}` | 单个 Bot 信息 / 卸载动态 Bot（仅所有者或管理员；删除数据库记录并注销运行时 Bot，配置文件中的 Bot 不可卸载） |
| GET | `/api/workspaces` | 列出当前账号可访问的工作区（含 Bot、模型、是否默认） |
| GET | `/api/workspaces/{bot}/files?path=` | 列出工作区目录（自动隐藏 `.browser`） |
| GET/PUT/POST/DELETE | `/api/workspaces/{bot}/files/{path}` | 读取/下载（`?download=1`）/ 写入（JSON `{"content"}` 或 `{"content_base64"}` 或原始请求体；支持 `append`）/ 删除文件或目录（目录非空需 `?recursive=1`）；读写上限 2 MiB，禁止访问 `.browser` |
| GET | `/api/auth/providers` | 登录方式（密码 / SSO 开关与登录入口） |
| GET | `/api/auth/oidc/start` · `/callback` | OIDC 登录（state cookie + nonce 校验，成功后发放会话 Cookie） |
| GET | `/manifest.webmanifest` · `/sw.js` | PWA 清单与服务脚本 |

### 0.5.0 配置示例片段

```json
{
  "routing": {
    "rules": [
      {"match": {"keywords": ["代码", "code"], "has_tools": true}, "model": "fast/coder"},
      {"match": {"has_images": true}, "model": "vision"}
    ],
    "fallbacks": ["deepseek/deepseek-chat"]
  },
  "connectors": {
    "github": {"kind": "github", "client_id": "${GITHUB_CLIENT_ID}", "client_secret": "${GITHUB_CLIENT_SECRET}", "scopes": ["repo", "read:user"]}
  },
  "billing": {
    "default_plan": "free",
    "plans": [
      {"id": "free", "name": "Free", "price_cents": 0, "monthly_tokens": 100000, "max_seats": 1},
      {"id": "pro", "name": "Pro", "price_cents": 2900, "monthly_tokens": 5000000, "max_seats": 10, "features": ["团队配额", "模板市场"]}
    ]
  },
  "sso": {
    "enabled": true, "issuer": "https://accounts.example.com", "client_id": "${OIDC_CLIENT_ID}",
    "client_secret": "${OIDC_CLIENT_SECRET}", "allowed_domains": ["example.com"], "auto_provision": true
  },
  "gateway": {
    "http": {"enabled": true, "public_url": "https://bot.example.com"},
    "email": {"enabled": true, "imap_host": "imap.example.com", "smtp_host": "smtp.example.com",
              "username": "bot@example.com", "password": "${EMAIL_PASSWORD}", "bots": {"assistant": "bot@example.com"}}
  },
  "mcp_servers": {
    "remote": {"url": "https://mcp.example.com/mcp", "transport": "http", "headers": {"Authorization": "Bearer ${MCP_TOKEN}"}}
  }
}
```

> 连接器令牌加密密钥由 `gateway.http.api_key` 经 SHA-256 派生；生产环境请设置强随机 `api_key`，更换后需重新连接已有 OAuth 账号。

### 知识库

| 方法 | 路径 | 说明 |
|---|---|---|
| GET/POST | `/api/kb` | 列表 / 创建 `{"name","description"}`（名称 `[A-Za-z0-9][A-Za-z0-9_.-]{0,63}`，冲突 409） |
| GET/DELETE | `/api/kb/{id}` | 详情（含文档列表）/ 删除 |
| GET/POST | `/api/kb/{id}/documents` | 文档列表 / 添加（JSON `{"title","content","mime"}` 或 multipart `file`） |
| DELETE | `/api/kb/{id}/documents/{docID}` | 删除文档及其索引 |
| POST | `/api/kb/{id}/search` | `{"query","top_k"}` → `{"hits":[{"kb","doc_id","title","chunk","content","score","mode"}]}` |

### OpenAI 兼容网关

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/v1/models` | 返回 provider 默认模型与 `<provider>/<model>` 组合（以及 Bot 名可寻址的模型，含 embedding/stt/tts/image 模型） |
| POST | `/v1/chat/completions` | 兼容 OpenAI：`model`、`messages`（字符串或 content parts，含 `image_url`）、`stream`、`tools`、`tool_choice` 透传、`temperature`、`top_p`、`max_tokens` / `max_completion_tokens`、`response_format` |
| POST | `/v1/completions` | 文本补全（字符串/数组 `prompt`，支持 `stream` 与 `echo`） |
| POST | `/v1/responses` | Responses API（`input` 字符串/数组/消息对象，`instructions`、`tools`、`stream` 事件流） |
| POST | `/v1/embeddings` | 向量嵌入（`input` 字符串或数组，返回 `object:"list"` 与索引） |
| POST | `/v1/audio/transcriptions` · `/v1/audio/speech` | 语音转文字（multipart 或 JSON）/ 语音合成（返回原始音频） |
| POST | `/v1/images/generations` | 图片生成（`n` 1–4，`response_format` 支持 `url`（data URL）与 `b64_json`；可通过 `bot` 选择媒体模型） |

- `model` 可填 Bot 名、provider 名、provider 默认模型或 `<provider>/<model>`；未知模型 404。
- 流式返回标准 `chat.completion.chunk`（首包 role delta、内容 delta、tool_calls delta 带 `index`、最终 finish chunk、usage chunk 与 `data: [DONE]`）；流开始前的上游失败返回 OpenAI 风格 JSON 错误，流开始后以 error chunk + `[DONE]` 结束。
- 每次调用按 `pricing`（数据库覆盖优先）记账并写入用量事件（`bot=openai-gateway`），同样受用户月度配额与 Key 月度限额约束（超限 429 `rate_limit_error`）。
- 错误统一为 `{"error":{"message":"...","type":"..."}}`；上游 429 映射 429、400/422 映射 400、401/403 映射 502、超时 504。

### 鉴权优先级

1. 请求头 `Authorization: Bearer <key>` 或 `X-API-Key: <key>`：先匹配静态 `gateway.http.api_key`（admin，Source=`static`），再匹配用户个人 Key（`mb_…`，以所属用户身份与角色鉴权，Source=`api_key`）。
2. Cookie `mb_session`（HttpOnly、SameSite=Lax，HTTPS 下自动加 Secure；非 GET 请求校验 `Origin`/`Referer` 与 Host 同源）。
3. 若未配置静态 `api_key` 且尚未有任何账户：允许匿名引导（仅用于首次初始化），创建首个账户后关闭。

登录/注册接口按 IP 限流（20/min，突发 5）；个人 Key 可设置独立 RPM 限流与月度 Token 限额。客户端 IP 优先取 `X-Forwarded-For` 首个合法地址与 `X-Real-IP`，回退到 `RemoteAddr`；**反代必须自行追加/覆盖这两个请求头**，否则客户端可伪造 IP 绕过基于 IP 的限流。

### Prometheus 指标

原有指标：`magicbot_inbound_messages_total{platform}`、`magicbot_turn_outcomes_total{platform,outcome}`、`magicbot_rate_limited_total{scope}`、`magicbot_dispatch_panics_total{platform}`、`magicbot_bot_turns_total{bot,outcome}`、`magicbot_llm_requests_total{bot,model,outcome}`、`magicbot_llm_request_duration_seconds`、`magicbot_llm_tokens_total{bot,model,kind}`、`magicbot_llm_retries_total{reason}`、`magicbot_active_turns{bot}`、`magicbot_tool_calls_total{tool,outcome}`、`magicbot_tool_duration_seconds`、`magicbot_http_requests_total{method,route,status}`、`magicbot_http_request_duration_seconds`、`magicbot_build_info{version}`。

0.4.0 新增：`magicbot_moderation_blocked_total{stage}`（input/output）、`magicbot_openai_gateway_requests_total{model,stream,outcome}`。

## 部署与运维

```bash
make build            # 构建 bin/magic-bot（嵌入已构建的 web/dist）
make web-build        # 构建 React 控制台（web/dist）；改前端后执行
make web-deps         # 安装前端依赖（npm install）
make web-dev          # 启动 Vite 开发服务器（代理到 127.0.0.1:8765）
make check            # gofmt 检查 + go vet + 单元测试
make race             # 竞态检测（需 cgo / C 编译器）
make smoke            # 真实二进制端到端冒烟（需 python3）
make docker           # 构建容器镜像
```

- **Docker**：多阶段构建（Node 22 构建 `web/dist` + Go `CGO_ENABLED=0` 静态二进制 + alpine + 非 root 用户，暴露 8765/8766）；`docker-compose.yml` 只读根文件系统、`no-new-privileges`、`tmpfs /tmp`、健康检查，`./data` 挂载（包含 SQLite 数据库）。
- **systemd**：`deploy/magic-bot.service` 带 `NoNewPrivileges`、`ProtectSystem=strict`、`PrivateTmp`，仅 `data` 目录可写。
- **CI**：`.github/workflows/ci.yml` 执行 Node 构建前端、gofmt/vet/`go test -race`/build/smoke。
- **反向代理**：公网通过 Nginx/Caddy 终止 TLS 转发到 `127.0.0.1:8765`（服务本身只讲 HTTP；Cookie 的 `Secure` 依据 TLS 或 `X-Forwarded-Proto: https` 判断，反代请透传该头）；反代需覆盖写入 `X-Forwarded-For`/`X-Real-IP`（丢弃客户端自带的同名头），Webhook 端口仅对内网/反代开放。
- **备份**：备份 `data/` 目录即可（`magic-bot.db` 与 WAL 文件、记忆文件、提醒）。SQLite 为 WAL 多连接模式（最多 8 连接，写事务以 `_txlock=immediate` 串行化），请勿多实例同时挂载同一数据目录。
- **端到端冒烟**：`python scripts/smoke.py --bin bin/magic-bot.exe` 会启动真实二进制 + 假 OpenAI 服务 + 假钉钉接收端，覆盖静态密钥 / 账号注册登录 / CSRF / RBAC、工具流式、多模态、审核拦截、API Key、知识库、`/v1` 网关闭环、配额、用量报表、审计、指标、安全头、钉钉签名回调与 `-check`。

## 项目结构

```
cmd/magic-bot/       入口：装配 SQLite、Bot、知识库、MCP、渠道、审批/技能/例行任务/连接器/媒体/SSO 与调度器，优雅退出
internal/config/     配置加载、${ENV} 展开、默认值与校验（routing/connectors/billing/sso/email）
internal/store/      SQLite 数据层（schema v3）：迁移、用户、会话 Cookie、API Key、用量计费、知识库、审计、审批、技能、例行任务、OAuth 账号、模板、团队、邀请/订单/2FA/单价覆盖、动态 Bot
internal/auth/       PBKDF2 密码哈希、会话/API Key 生成与哈希
internal/llm/        Chat 抽象 + OpenAI 兼容客户端（tool calls / SSE / 重试 / 并发 / embeddings / 语音 / 图片生成）
internal/session/    会话存储（SQLite 后端 + 旧 JSON 目录迁移）
internal/tool/       工具接口、注册表、内置工具、SSRF 防护、calculator、ask_bot
internal/kb/         知识库：切片、embedding、向量/关键词混合检索、knowledge_search 工具
internal/mcp/        MCP 客户端：stdio 与 Streamable HTTP（含 SSE 响应），initialize / tools list / tools call
internal/approval/   人工审批：策略匹配、阻塞等待、持久化与通知
internal/routine/    cron 解析（5 段 + 宏）、例行任务调度与事件触发、幂等执行记录
internal/skill/      技能存储、提示词注入、会话提炼（Summarize）
internal/connector/  OAuth2 连接器：授权 URL、令牌交换/加密存储/刷新、带鉴权的 REST 调用工具
internal/workspace/  每 Bot 持久工作区：路径逃逸防护、文件工具、shell_exec、browser_open（cookie 持久化）
internal/docgen/     纯标准库 docx/xlsx/pptx/pdf 生成与文本提取
internal/media/      语音转写/合成、图片生成、文档读写工具
internal/mailbot/    邮箱渠道：IMAP over TLS 收信、SMTP 发信、多邮箱→Bot 路由、email_send
internal/sso/        OIDC 登录：Discovery、授权码交换、JWKS 验签、userinfo 回退
internal/format/     Markdown 渲染：Telegram HTML、Slack mrkdwn
internal/schedule/   提醒调度：JSON 持久化、到点投递
internal/bot/        Bot 内核（人格、记忆、agent loop、配额、审核、多模态、模型路由、审批集成、多 Bot 协作/群聊）+ Manager
internal/gateway/    渠道调度 + 适配器
  httpapi.go          HTTP API 中间件、路由、聊天/会话接口；embedded SPA 静态资源与回退
  auth_api.go         注册/登录/会话/API Key/管理员/用量/配额/审计
  kb_api.go           知识库管理 API
  openai_api.go       OpenAI 兼容 /v1 网关
  grok_api.go         0.5.0 新能力 API（审批/技能/例行任务/连接器/群聊/媒体/计费/团队/模板/SSO/PWA）
  telegram.go / telegram_stream.go / feishu.go / dingtalk.go / slack.go / webhook.go
internal/metrics/    Prometheus 文本指标库
internal/ratelimit/  令牌桶限流
internal/errs/       错误分类与用户文案映射
web/                 React + TypeScript + Vite 控制台工程（package.json / vite.config.ts / src/pages|components|...）
  embed.go           //go:embed all:dist，向 Go 暴露构建产物（dist 需随仓库提供或先 npm run build）
  dist/              构建产物（index.html + assets/*.js|*.css + PWA 静态文件）
scripts/smoke.py     端到端冒烟脚本
deploy/              systemd 单元
```

## 测试

```bash
cd web && npm run build            # 前端类型检查 + 构建（需先 npm install）
go vet ./... && go test -timeout 300s ./...
go test -race -timeout 300s ./...   # 需 CGO_ENABLED=1 与 C 编译器
python scripts/smoke.py --bin bin/magic-bot.exe
```

## 已知限制

- **单实例 SQLite**：数据层为本地 SQLite（WAL），不支持多副本水平扩展/共享状态；横向扩展需外接 PostgreSQL 等并改造 `internal/store`。
- **账号体系**：内置邮箱验证、找回密码、会话管理与 TOTP 两步验证，但邮件发送依赖 `gateway.email.smtp_host` 配置的 SMTP（未配置时相关接口返回 501，注册直接登录）；OIDC SSO 已支持，但不含 SAML、SCIM 或企业目录同步。公开注册请谨慎开启，建议配合反代限流/验证码。
- **多租户与计费**：会话、API Key、用量、私有知识库、技能、例行任务、模板、动态 Bot、工作区 API 与 OAuth 账号已按用户/团队隔离；但配置文件中的 Bot、模型路由与静态密钥仍为全局共享。付费套餐通过待支付订单 + 管理员确认生效（不含在线支付网关/发票/自动续费）；模型单价可通过 `/api/pricing` 数据库覆盖。
- **知识库**：支持纯文本与 PDF/DOCX/XLSX/PPTX 直接上传提取文本（旧版 Office 与其他二进制格式返回 415）；向量存储为 BLOB 全表扫描（适合中小规模，十万级以上建议换向量库）；检索为向量+关键词混合打分，未接入外部 rerank 模型。
- **MCP**：支持 stdio 与 Streamable HTTP（含 SSE 响应），未支持已弃用的旧版 HTTP+SSE 传输；stdio Server 进程随主进程退出而终止；审批仅覆盖 Bot 工具调用，不拦截 MCP 连接建立。
- **工作区与终端**：`shell_exec` 在主机上以 magic-bot 进程权限执行（非容器内隔离），默认要求人工审批但 `ask_first: []` 可关闭；生产环境请以低权限用户运行或放入容器/沙箱；`browser_open` 仅支持 GET 导航与正文/链接提取，不执行 JavaScript、不做登录表单交互。
- **邮箱渠道**：为简化部署未内置 SPF/DKIM/DMARC 校验，发件依赖外部 SMTP；仅支持单邮箱账号（`username`）与 TLS（993/465/587），不含 OAuth 邮箱（Gmail API）接入；附件会被忽略。
- **语音与文档**：语音/图片/文档能力取决于所配 provider 是否提供 OpenAI 兼容的 `audio/transcriptions`、`audio/speech`、`images/generations`；生成的 Office/PDF 为纯文本结构（无样式、表格仅基础行列、PDF 仅 Helvetica ASCII，非拉丁字符无法正确显示）。
- **SSO**：仅 OIDC 授权码流程；`auto_provision: false` 时需管理员先创建同邮箱账户；未实现 RP-Initiated Logout 与组/角色映射（仅 `default_role`）。
- **模型/平台联调**：Telegram/飞书/钉钉/Slack/邮箱与真实 LLM/OAuth/OIDC 提供方未使用生产凭据做长期联调与压测，上线前请按实际租户完成真实链路验证。
- **内容安全**：仅关键词过滤，不是语义分类器；对模型提示注入与越狱无完整防护。
- **定时提醒**：只能投递到支持主动推送的渠道（Telegram/飞书/钉钉/Slack/邮箱）；Web 控制台（http）收不到提醒。例行任务可投递到已注册渠道。
