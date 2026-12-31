# magic-bot

一个纯 Go、无 cgo 的多渠道 AI Bot 与商业网关。单二进制内嵌 React 控制台，用 OpenAI 兼容模型驱动，支持工具调用、工作区/终端、长期记忆、知识库 RAG、MCP、OAuth 连接器、例行任务、人工审批、账号计费与团队协作；可接入 Telegram、飞书、钉钉、Slack、邮箱，并对外提供 HTTP API 与 **OpenAI 兼容的 `/v1` 接口**。

当前版本：0.5.1（未发布改动见 [CHANGELOG.md](CHANGELOG.md)）

## 目录

- [核心能力](#核心能力)
- [架构一览](#架构一览)
- [快速开始](#快速开始)
- [配置说明](#配置说明)
- [渠道接入](#渠道接入)
- [HTTP API](#http-api)
- [部署与运维](#部署与运维)
- [项目结构](#项目结构)
- [测试](#测试)
- [已知限制](#已知限制)

## 核心能力

**Agent 与工具**
- OpenAI 兼容接口（DeepSeek / OpenAI / Ollama / vLLM / 硅基流动等），多轮 tool calling、流式输出、`temperature` / `top_p` / `max_tokens` / `response_format` 透传
- 内置工具（按 Bot 白名单裁剪）：`web_search`、`web_fetch`、`current_time`、`calculator`、`remember` / `recall_memory`、`remind` / `list_reminders` / `cancel_reminder`、`knowledge_search`、工作区文件读写、`shell_exec`、`browser_open`
- **云端工作区**：每个 Bot 独立目录，路径穿越/绝对路径/符号链接逃逸防护；`shell_exec` 默认 30s 超时、64KB 输出上限，Linux 下自动探测 `bwrap`/`firejail` 做文件系统级沙箱（只读根目录 + 仅工作区可写）；`browser_open` 仅 GET、持久化 cookie，遇 SPA/脚本页面自动用本机 Chrome/Edge 无头渲染执行 JavaScript（`render` 可强制）
- **MCP**：stdio、Streamable HTTP（含 SSE 响应）与旧版 HTTP+SSE（`transport: "sse"`）三种传输，工具以 `mcp_<server>_<tool>` 暴露
- **人工审批（HITL）**：命中 `ask_first` 的工具调用阻塞等待人工裁决（默认 120s 超时=拒绝），`anti_jobs` 硬拒绝；默认 `ask_first` 含 `shell_exec`、`workspace_delete`、`email_send`、`mcp_*`；审批记录按请求者隔离，审批请求实时推送到控制台通知
- **模型路由与回退**：按关键词/长短/工具/图片条件选择模型，支持 fallback 链自动切换
- **长期记忆隔离**：按账号 / 平台用户 / 会话分文件存储，不同用户不共享

**知识与能力扩展**
- **知识库 RAG**：文档切片（800 rune / 120 重叠）、向量化（配置 `embedding_model`）与向量+关键词混合检索，未配置向量时自动回退关键词检索；向量检索使用内存 IVF 索引（<256 条精确扫描，否则 k≈√n 质心、nprobe 2–8），索引缓存 2 分钟并在文档写入/删除时失效；支持直接上传 PDF / DOCX / XLSX / PPTX 提取文本
- **Skills**：可复用流程注入系统提示词，支持从会话自动提炼（`/api/skills/record`），按所有者隔离
- **Routines（例行任务）**：5 段 cron / `@daily` 宏 / 事件触发（`POST /api/events/<event>`，支持通配符与 `idem` 幂等键）、试运行、执行记录、暂停恢复
- **OAuth 连接器**：GitHub / Google / Slack / Notion / 自定义，令牌 AES-256-GCM 加密存储并按需刷新
- **语音与文档**：语音转写/合成、图片生成、纯 Go 解析与生成 docx / xlsx / pptx / pdf；PDF 支持中文（Type0 `STSong-Light` + UTF-16BE，`UniGB-UCS2-H`）与中英混排

**多渠道**
- **Telegram**：长轮询、编辑式流式、群聊 @ 触发、白名单、命令菜单、图片/语音输入
- **飞书**：共享 Webhook、签名/解密、编辑式流式、图片消息
- **钉钉**：HMAC 签名 + 时间戳窗口、msgId 去重、`sessionWebhook` 回复
- **Slack**：签名校验、`chat.postMessage` / `chat.update` 流式、图片附件
- **邮箱**：IMAP over TLS 收信、SMTP 发信，多邮箱按收件人地址路由到不同 Bot；入站校验 SPF / DKIM / DMARC（结果标注或按策略拒收），出站支持 DKIM 签名
- **Web 控制台**：React 19 + TypeScript + Vite，构建产物嵌入二进制；覆盖对话、群聊、机器人管理（新建/编辑/删除动态机器人）、知识库（知识库与文档编辑）、技能、例行任务、提醒、审批、媒体、连接器、模板市场、工作区、API Keys、用量计费、团队、账号安全与管理后台；支持明暗主题、PWA 与中文 / English 双语界面（登录页、顶栏或命令面板随时切换，首次访问跟随浏览器语言）；对话回复支持 Markdown 与代码块复制、停止生成/重新生成、草稿保存、智能吸底，全局提供 `Ctrl/Cmd+K` 命令面板、统一确认弹窗与可堆叠 Toast 通知
- **多 Bot 协作**：`ask_bot` 工具与 `POST /api/group/chat` 群聊
- **提醒与通知中心**：控制台「提醒」页可新建/删除定时提醒；顶栏通知铃铛通过 SSE（`/api/notifications/stream`）实时接收提醒、例行任务结果与审批通知，并保留未读计数

**账号、计费与安全**
- 邮箱 + 密码注册/登录（PBKDF2-HMAC-SHA256 210k 次）、HttpOnly Cookie 会话、`admin`/`user` 角色、首个账户自动成为管理员
- 修改密码、会话管理、TOTP 两步验证、邮箱验证与密码重置、团队邀请、计费订单与管理员确认、模型单价覆盖
- **在线支付与发票**：配置 `billing.payment`（Stripe）后，`POST /api/billing/orders/{id}/pay` 生成 Checkout 链接；支付回调验签并幂等结算（订单转 paid、套餐生效、生成发票）；支持按订单开票与退款
- 个人 API Key（`mb_` 前缀，仅存 SHA-256 哈希，可设 RPM 与月度 Token 上限，可撤销）
- 聊天回合、`/v1` 网关与媒体调用统一写入用量账本，支持月度 Token 配额、Key 限额与团队共享池；超限返回 429
- 可选 OIDC SSO 登录（Discovery + 授权码 + JWKS 验签）与 SAML 2.0 SP 登录（HTTP-Redirect AuthnRequest / HTTP-POST 断言消费，XML 签名验签、防断言包装）；SCIM 2.0 用户供给接口（`/scim/v2/*`，Bearer Token）
- 安全基线：CSP 等安全响应头、CSRF 同源校验、SSRF 防护（全部 IP 解析 + 逐跳复验重定向）、登录/接口限流、敏感词过滤、提示注入启发式检测与工具输出隔离（`<untrusted_tool_output>` 包裹 + 系统安全规则）、审计日志、`DisallowUnknownFields` 严格配置校验

## 架构一览

```
渠道层   Telegram / 飞书 / 钉钉 / Slack / 邮箱 / HTTP API / OpenAI 兼容 /v1
             │
调度网关 internal/gateway（鉴权、限流、Webhook 验签、SSE 流式、内嵌控制台）
             │
Bot 内核 internal/bot（人格、记忆隔离、agent loop、路由回退、审批、配额、多模态）
   ├─ internal/llm        模型客户端（tool calls / SSE / 重试 / 并发 / embedding / 语音 / 图片）
   ├─ internal/tool       内置工具 + SSRF 防护 + MCP 工具
   ├─ internal/approval   人工审批      ├─ internal/routine   cron 与事件任务
   ├─ internal/skill      技能          ├─ internal/connector OAuth 连接器
   ├─ internal/kb         知识库        ├─ internal/workspace 工作区/终端/浏览器
   ├─ internal/media      媒体          └─ internal/docgen    文档生成与解析
             │
存储层   internal/store（SQLite，WAL，schema v5，自动迁移）/ 记忆与提醒文件
   └─ internal/notify 站内通知中心（按用户 SSE 推送）
```

## 快速开始

环境要求：Go 1.26+；SQLite 使用纯 Go 驱动，无需 cgo；仓库自带 `web/dist`，仅修改前端时需要 Node.js 22。

```bash
cp config.example.json config.json     # 填 base_url / model，密钥支持 ${ENV} 占位
export DEEPSEEK_API_KEY=sk-...         # 或直接写入 config.json
make build                             # 构建 bin/magic-bot（内嵌 web/dist）
./bin/magic-bot -config config.json    # 打开 http://127.0.0.1:8765/
```

首次访问控制台会引导创建管理员账户；之后 `/api/*`、`/metrics`、`/v1/*` 均需登录 Cookie、个人 API Key 或静态 `api_key`。

```bash
./bin/magic-bot -config config.json -check            # 仅校验配置（拼错字段会直接报错）
./bin/magic-bot -config config.json -log-format json  # JSON 结构化日志
./bin/magic-bot -version
```

前端开发：先启动后端，再在 `web/` 执行 `npm run dev`，Vite（5173）会把 `/api`、`/v1`、`/metrics`、`/healthz` 代理到 `127.0.0.1:8765`。

### 最小调用示例

```bash
# 1) 初始化管理员（返回 Set-Cookie: mb_session=...）
curl -i http://127.0.0.1:8765/api/auth/register -H 'Content-Type: application/json' \
  -d '{"email":"admin@example.com","password":"password123","name":"Admin"}'

# 2) 创建个人 API Key（明文只返回这次）→ {"key":{...},"api_key":"mb_..."}
curl -s http://127.0.0.1:8765/api/keys -H 'Content-Type: application/json' -b cookies.txt \
  -d '{"name":"ci","rpm_limit":0,"monthly_token_limit":0}'

# 3) 对话
curl -s http://127.0.0.1:8765/api/chat -H 'Authorization: Bearer mb_...' \
  -H 'Content-Type: application/json' -d '{"session_id":"demo","text":"现在几点？"}'

# 4) OpenAI 兼容网关
curl -s http://127.0.0.1:8765/v1/chat/completions -H 'Authorization: Bearer mb_...' \
  -H 'Content-Type: application/json' \
  -d '{"model":"deepseek-chat","messages":[{"role":"user","content":"你好"}]}'
```

## 配置说明

参考 [config.example.json](config.example.json)。JSON 中所有字符串均支持 `${ENV}` 展开；配置启用严格解析，未知字段会导致启动失败。

### 顶层字段

| 字段 | 说明 |
|---|---|
| `data_dir` | 运行数据目录（默认 `data`，相对配置文件所在目录）；SQLite 位于 `<data_dir>/magic-bot.db`，工作区位于 `<data_dir>/workspaces/<bot>` |
| `default_bot` | 渠道未指定 Bot 时使用 |
| `providers.<name>` | `type`（仅 `openai`）、`base_url`、`api_key`、`model`、`timeout_seconds`、`max_retries`（默认 2）、`max_concurrent`（默认 16）、`embedding_model`、`stt_model`、`tts_model`、`tts_voice`、`image_model` |
| `bots.<name>` | `provider`（必填）、`model`、`display_name`、`system_prompt`、`max_history`（40）、`max_tool_rounds`（6）、`memory_file`、`tools`（白名单，空=全部，`["none"]`=禁用）、`knowledge_bases`、`mcp_servers`、`max_input_chars`（8000）、`max_context_chars`（32000）、`daily_token_limit`（0=不限）、`inject_time`（true）、`allow_private_hosts`（false）、`workspace`、`skills`、`connectors`、`email_address`、`ask_first`（默认 `["shell_exec","workspace_delete","email_send","mcp_*"]`，显式 `[]` 关闭）、`anti_jobs`、`allow_shell`（true） |
| `gateway` | 渠道与全局调度配置，见下表 |
| `routing` | `rules`（`keywords`/`has_tools`/`has_images`/`min_chars`/`max_chars` → `model`）与 `fallbacks`（模型 spec 列表，格式 `<provider>/<model>` 或 `<provider>`） |
| `connectors.<name>` | `kind`（`github`/`google`/`slack`/`notion`/`generic`）、`client_id`、`client_secret`、`auth_url`/`token_url`/`api_base`、`scopes`、`redirect_url`；回调默认 `<public_url>/api/oauth/<name>/callback` |
| `billing` | `default_plan`、`plans`：`[{"id","name","price_cents","monthly_tokens","max_seats","features":[]}]`；`payment`：`provider`（`stripe`，空=禁用在线支付）、`secret_key`、`webhook_secret`、`currency`（默认 `usd`）、`api_base`、`success_url`、`cancel_url` |
| `sso` | `enabled`、`issuer`、`client_id`、`client_secret`、`redirect_url`、`scopes`、`auto_provision`、`default_role`、`allowed_domains`、`label`；`saml`：`enabled`、`idp_sso_url`、`idp_entity_id`、`idp_certificate`（PEM 或 base64 DER）、`entity_id`、`acs_url`、`name_id_format`、`attribute_email`（默认 `email`，回退 NameID）、`attribute_name`（默认 `displayName`/`name`）、`auto_provision`、`default_role`、`allowed_domains`、`label` |
| `scim` | `enabled`、`token`（SCIM Bearer Token，空=未启用） |
| `sandbox` | `mode`：`auto`（默认，探测 `bwrap`/`firejail`）、`bwrap`、`firejail`、`none`；`browser`：无头浏览器可执行文件路径（覆盖自动探测） |
| `pricing.<model>` | `prompt_per_million` / `completion_per_million`（美元 / 百万 token），用于成本记账；可被数据库覆盖项覆盖 |
| `safety` | `banned_words`（输入/输出敏感词，不区分大小写，命中即拦截）、`prompt_injection`（默认 true）、`injection_action`（`warn` 默认仅标注/计数，或 `block` 直接拦截）、`isolate_tool_output`（默认 true，工具结果包裹为不可信数据） |
| `mcp_servers.<name>` | stdio：`command`、`args`、`env`；Streamable HTTP：`url`、`transport: "http"`、`headers`；旧版 HTTP+SSE：`url`、`transport: "sse"` |
| `gateway.max_concurrent_turns` | 全局并发回合上限（默认 32，负=不限） |
| `gateway.user_rate_limit_per_minute` | 每平台用户每分钟消息上限（默认 30） |
| `gateway.turn_timeout_seconds` | 单回合超时（默认 300） |
| `gateway.webhook_listen` | Webhook 共享监听地址，默认 `127.0.0.1:8766` |

`gateway` 下的渠道配置：

| 字段 | 关键项 |
|---|---|
| `telegram` | `enabled`、`token`、`allow_groups`、`allowed_users`、`stream`（true）、`bot` |
| `http` | `enabled`、`listen`（`127.0.0.1:8765`）、`api_key`、`enable_ui`、`bot`、`rate_limit_per_minute`（120）、`rate_limit_burst`（30）、`max_body_bytes`（8 MiB）、`cors_origins`、`allow_registration`（false，管理员可在控制台「用户管理」动态开启/关闭普通用户自助注册，设置持久化到数据库并覆盖该默认值）、`session_ttl_hours`（168，上限 2160）、`public_url` |
| `feishu` | `enabled`、`app_id`、`app_secret`、`verification_token`、`encrypt_key`、`allowed_users`、`stream`（false）、`bot` |
| `dingtalk` | `enabled`、`secret`、`bot` |
| `slack` | `enabled`、`bot_token`、`signing_secret`、`allowed_users`、`stream`（true）、`bot` |
| `email` | `enabled`、`imap_host`/`imap_port`（993 TLS）、`smtp_host`/`smtp_port`（587 STARTTLS，465 直连 TLS）、`username`、`password`、`from_name`、`poll_seconds`（30）、`bots`（`{"bot名":"地址"}`）、`verify_inbound`（默认 true，SPF/DKIM/DMARC 校验）、`auth_policy`（`annotate` 默认写入 `[mail-auth]` 前缀 / `reject` 丢弃 DMARC 未通过邮件）、`dns_resolver`（如 `1.1.1.1:53`，空=系统解析器）、`dkim_domain`/`dkim_selector`/`dkim_private_key`（出站 DKIM 签名）；同一组 SMTP 配置也用于邮箱验证与找回密码邮件 |

### MCP 接入示例

```json
{
  "mcp_servers": {
    "filesystem": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/srv/data"],
      "env": {}
    },
    "remote": {
      "url": "https://mcp.example.com/mcp",
      "transport": "http",
      "headers": { "Authorization": "Bearer ${MCP_TOKEN}" }
    },
    "legacy": {
      "url": "https://mcp.example.com/sse",
      "transport": "sse"
    }
  },
  "bots": {
    "assistant": {
      "provider": "deepseek",
      "mcp_servers": ["filesystem", "remote"],
      "knowledge_bases": ["handbook"]
    }
  }
}
```

MCP Server 启动失败只记录日志，不影响主进程启动；stdio 子进程随主进程退出而终止。

## 渠道接入

| 渠道 | 接入方式 | 要点 |
|---|---|---|
| Web 控制台 / HTTP API | 默认 `127.0.0.1:8765` | 内嵌 React 控制台，提供完整管理 API |
| OpenAI 兼容网关 | 同端口 `/v1/*` | 可接入 OpenAI SDK、Cherry Studio、Dify 等 |
| Telegram | 长轮询，无需公网回调 | @BotFather 取 token；群内默认仅 @机器人 / 回复机器人消息时响应 |
| 飞书 | `https://<域名>/webhook/feishu` | 订阅 `im.message.receive_v1`，开启机器人能力并申请 `im:message:send_as_bot` |
| 钉钉 | `https://<域名>/webhook/dingtalk` | 配置 `secret` 校验签名与时间戳（±1 小时）；回复走 `sessionWebhook` |
| Slack | `https://<域名>/webhook/slack` | 订阅 `app_mention`、`message.im`，需要 `chat:write` 权限 |
| 邮箱 | IMAP 收信 + SMTP 发信 | 收件地址决定由哪个 Bot 回复；仅支持 TLS；入站做 SPF/DKIM/DMARC 校验（`verify_inbound`/`auth_policy`），出站可选 DKIM 签名 |

## HTTP API

### 对话与会话

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/chat` / `/api/chat/stream` | `{"session_id","text","bot?","images":[...]}`；流式接口为 SSE（`delta` / `done` / `error`） |
| POST | `/api/reset` | 清空会话 `{"session_id","bot?"}` |
| POST | `/api/group/chat` / `/api/group/chat/stream` | 多 Bot 群聊 `{"group_id?","bots":[...],"message"}`（最多 8 个）；流式接口为 SSE（`delta` / `done` / `error`） |
| GET/DELETE | `/api/group/{groupID}` | 读取 / 清空当前账号在该群的历史记录（按账号隔离） |
| GET | `/api/bots`、`/api/bots/{name}` | Bot 列表 / 单个 Bot 信息；`DELETE /api/bots/{name}` 卸载动态 Bot |
| GET | `/api/sessions?q=&limit=&offset=&bot=` | 分页会话摘要，`q` 按标题/ID 搜索（按用户隔离，管理员可用 `all=1` 查看全部） |
| GET/PATCH/DELETE | `/api/sessions/{id}` | 会话详情 / 重命名（`{"title"}`，≤120 字符）/ 删除 |

### 账号、Key 与计费

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/auth/register` · `/login` · `/logout` | 注册（首个账户为管理员）、登录（支持 `totp`）、登出 |
| GET/PATCH | `/api/auth/me`、`/api/auth/providers`、`/api/auth/oidc/start` · `/callback` | 当前身份（`PATCH` 修改显示名称）/ 登录方式 / OIDC 登录 |
| POST | `/api/auth/change-password` · `/forgot-password` · `/reset-password` | 修改密码、找回与重置密码（需配置 SMTP） |
| POST | `/api/auth/verify-email` · `/resend-verification` | 邮箱验证与重发 |
| GET/DELETE/POST | `/api/auth/sessions`、`/api/auth/sessions/{id|others}`、`/api/auth/logout-all` | 登录会话管理与撤销 |
| GET/POST | `/api/auth/2fa`、`/api/auth/2fa/setup|enable|disable` | TOTP 两步验证 |
| GET/POST/DELETE | `/api/keys`、`/api/keys/{id}` | 个人 API Key 列表 / 创建（明文仅返回一次）/ 撤销 |
| GET | `/api/usage/summary` · `/api/usage/events` | 用量汇总（按日期/模型/Bot 拆分、月度配额）与明细 |
| GET | `/api/pricing`；PUT/PATCH/DELETE `/api/pricing/{model}` | 模型单价与管理员覆盖 |
| GET/POST | `/api/billing/plans`、`/api/billing/subscription` | 套餐列表；套餐切换仅管理员可用（普通用户走订单） |
| GET/POST/DELETE | `/api/billing/orders`、`/api/billing/orders/{id}`、`/api/billing/orders/{id}/confirm` | 下单 / 查看 / 取消 / 管理员确认收款 |
| POST | `/api/billing/orders/{id}/pay` | 创建 Stripe Checkout Session，返回 `checkout_url`（需配置 `billing.payment`） |
| POST | `/api/billing/payment/webhook` | Stripe Webhook（验签 `Stripe-Signature`，幂等结算并生成发票） |
| GET | `/api/billing/invoices`、`/api/billing/invoices/{id}`；POST `/api/billing/invoices/{id}/refund` | 发票列表/详情（仅本人或管理员）与退款（管理员） |
| GET/POST/PATCH/DELETE | `/api/admin/users`、`/api/admin/users/{id}`、`/api/admin/audit` | 用户管理与审计日志（管理员） |

### 扩展能力

| 方法 | 路径 | 说明 |
|---|---|---|
| GET/POST/PATCH/DELETE | `/api/kb`、`/api/kb/{id}`、`/api/kb/{id}/documents` | 知识库与文档管理；`POST /api/kb/{id}/search` 检索 |
| GET/POST/PATCH/DELETE | `/api/skills`、`/api/skills/{id}`；POST `/api/skills/record` | 技能管理与从会话提炼 |
| GET/POST/PATCH/DELETE | `/api/routines`、`/api/routines/{id}`、`/api/routines/{id}/run|runs|pause|resume` | 例行任务、立即执行、执行记录、暂停恢复 |
| POST | `/api/events/{event}?idem=` | 触发事件型例行任务（支持通配符） |
| GET/POST | `/api/approvals`、`/api/approvals/{id}`、`/api/approvals/{id}/resolve` | 人工审批列表、详情与裁决（仅请求者或管理员） |
| GET | `/api/notifications`、`/api/notifications/stream`；POST `/api/notifications/read`、`/api/notifications/{id}/read`；DELETE `/api/notifications/{id}` | 站内通知列表/未读数、SSE 实时推送、全部或单条标记已读、删除单条（按当前用户隔离） |
| GET/POST | `/api/reminders`、`DELETE /api/reminders/{id}` | 提醒列表/新建/取消（仅本人或管理员） |
| GET | `/api/auth/saml/metadata`、`/api/auth/saml/start`、`POST /api/auth/saml/acs` | SAML SP 元数据、登录发起（302 到 IdP）、断言消费 |
| GET/POST/PUT/PATCH/DELETE | `/scim/v2/ServiceProviderConfig`、`/scim/v2/Users`、`/scim/v2/Users/{id}`、`/scim/v2/Groups` | SCIM 2.0 用户供给（Bearer Token 或 `X-API-Key`），删除为软禁用 |
| GET/POST/DELETE | `/api/oauth/providers`、`/api/oauth/accounts`、`/api/oauth/{provider}/start` · `/callback` | OAuth 连接器 |
| POST | `/api/media/transcribe` · `/speech` · `/image` · `/parse` | 语音转写、语音合成、图片生成、文档解析 |
| GET/POST/PATCH/PUT/DELETE | `/api/templates`、`/api/templates/{id}`、`/api/templates/{id}/install` | 模板市场（搜索/分类/排序、公开或私有） |
| GET/POST/PATCH/DELETE | `/api/team`、`/api/team/members`、`/api/team/members/{id}`、`/api/team/invites`、`/api/team/invites/accept` | 团队、成员与邀请（7 天有效）；`PATCH` 改名、`DELETE` 解散/退出、`PATCH` 成员调整角色 |
| GET/PUT/POST/DELETE | `/api/workspaces`、`/api/workspaces/{bot}/files`、`/api/workspaces/{bot}/files/{path}`、`/api/workspaces/{bot}/dirs`、`/api/workspaces/{bot}/rename` | 工作区文件列表/读取/写入/删除、新建目录与重命名/移动（单文件 2 MiB，隐藏 `.browser`） |
| GET | `/api/channels` | 已配置消息渠道列表（启用状态、类型、绑定 Bot、回调地址，不暴露密钥） |
| GET | `/healthz`、`/readyz`、`/metrics`、`/api/stats` | 健康检查、Prometheus 指标（管理员）与运行统计 |

### OpenAI 兼容网关

| 方法 | 路径 |
|---|---|
| GET | `/v1/models` |
| POST | `/v1/chat/completions`、`/v1/completions`、`/v1/responses` |
| POST | `/v1/embeddings`、`/v1/audio/transcriptions`、`/v1/audio/speech`、`/v1/images/generations` |

- `model` 可填 Bot 名、provider 名、provider 默认模型或 `<provider>/<model>`；未知模型返回 404。
- 流式返回标准 chunk 与 `data: [DONE]`；错误统一为 OpenAI 风格 `{"error":{"message","type"}}`。
- 每次调用按单价（数据库覆盖优先）记账并写入用量事件，与聊天共享用户月度配额与 Key 限额，超限返回 429。

### 鉴权优先级

1. `Authorization: Bearer <key>` 或 `X-API-Key: <key>`：先匹配静态 `gateway.http.api_key`（管理员），再匹配个人 Key `mb_...`。
2. Cookie `mb_session`（HttpOnly、SameSite=Lax，HTTPS 下自动 Secure；非 GET 校验同源）。
3. 未配置静态 `api_key` 且尚无任何账户时，允许首次匿名引导创建管理员，创建后关闭。

客户端 IP 依次取 `X-Forwarded-For` 首个合法地址、`X-Real-IP`、`RemoteAddr`；反向代理必须覆盖写入这两个请求头。

## 部署与运维

```bash
make build       # 构建 bin/magic-bot
make web-build   # 重新构建 React 控制台到 web/dist（改前端后执行）
make check       # gofmt + go vet + 单元测试
make race        # 竞态检测（需 C 编译器）
make smoke       # 真实二进制端到端冒烟（需 python3）
make docker      # 构建容器镜像
```

- **Docker**：多阶段构建（Node 22 构建前端 + `CGO_ENABLED=0` 静态二进制 + alpine 非 root 运行），暴露 8765 / 8766。`docker-compose.yml` 启用只读根文件系统、`no-new-privileges`、tmpfs 与健康检查；`./data` 挂载保存 SQLite 与工作区。
- **systemd**：`deploy/magic-bot.service` 已内置 `ProtectSystem=strict`、`PrivateTmp` 等加固，仅数据目录可写。
- **CI**：`.github/workflows/ci.yml` 执行前端构建、gofmt、vet、`go test -race`、编译与冒烟测试。
- **反向代理**：服务本身只讲 HTTP。公网由 Nginx/Caddy 终止 TLS 并转发到 `127.0.0.1:8765`，透传 `X-Forwarded-Proto: https`，并**覆盖**写入 `X-Forwarded-For` / `X-Real-IP`；Webhook 端口仅对内网或反代开放。
- **备份**：备份整个 `data/` 目录即可（SQLite 数据库与 WAL、工作区、记忆、提醒）。请勿让多个实例同时挂载同一数据目录。
- **压测**：`python scripts/loadtest.py --url http://127.0.0.1:8765/healthz -c 32 -d 15` 输出吞吐与延迟分位（p50/p90/p95/p99），支持 `--bearer`/`--api-key`/`--body`/`--json`，仅依赖标准库；压测登录等限流接口时可加 `--allow-failures` 观察 429 比例。
- **密钥**：生产环境通过环境变量注入 `api_key` / 各类 secret。OAuth 连接器令牌加密密钥由 `gateway.http.api_key` 经 SHA-256 派生，更换后需重新连接账号。
- **高风险提示**：`shell_exec` 默认需人工审批；Linux 上安装 `bwrap` 或 `firejail` 后会自动以文件系统沙箱运行（只读根目录、仅工作区可写），Windows/macOS 无内置沙箱，建议以非 root 运行并置于容器中，不要把敏感目录挂进工作区。无头渲染需要本机安装 Chrome/Edge/Chromium（或用 `sandbox.browser`/`MAGICBOT_BROWSER` 指定路径）。

## 项目结构

```
cmd/magic-bot/       入口：装配 SQLite、Bot、知识库、MCP、渠道、审批/技能/例行任务/连接器/媒体/SSO，优雅退出
internal/config/     配置加载、${ENV} 展开、默认值与严格校验
internal/store/      SQLite 数据层（schema v5）：用户、会话、Key、用量、知识库、审计、审批、技能、例行任务、OAuth、模板、团队、订单、发票、2FA、动态 Bot
internal/auth/       PBKDF2 密码哈希、会话与 API Key 生成/哈希
internal/bot/        Bot 内核（人格、记忆、agent loop、路由、配额、审核、多模态、审批集成）+ Manager
internal/llm/        OpenAI 兼容客户端（tool calls / SSE / 重试 / 并发 / embedding / 语音 / 图片）
internal/tool/       工具接口、内置工具、SSRF 防护、calculator、ask_bot
internal/mcp/        MCP 客户端（stdio、Streamable HTTP 与 HTTP+SSE）
internal/kb/         知识库：切片、embedding、混合检索
internal/approval/   人工审批：策略匹配、阻塞等待、持久化与通知
internal/routine/    cron 解析（5 段 + 宏）、例行任务调度、事件触发
internal/skill/      技能存储、提示词注入、会话提炼
internal/connector/  OAuth2 连接器：授权、令牌加密存储与刷新、REST 调用工具
internal/workspace/  每 Bot 持久工作区：逃逸防护、文件工具、shell_exec（bwrap/firejail 沙箱）、browser_open（无头渲染）
internal/docgen/     纯标准库 docx / xlsx / pptx / pdf 生成与提取
internal/media/      语音转写/合成、图片生成、文档读写工具
internal/mailbot/    邮箱渠道（IMAP/SMTP、SPF/DKIM/DMARC 校验、出站 DKIM 签名）
internal/sso/        OIDC 登录（Discovery / 授权码 / JWKS / userinfo 回退）与 SAML 2.0 SP（AuthnRequest / 元数据 / XML 验签）
internal/notify/     站内通知中心（按用户分组、最近 100 条、未读数）
internal/format/     Markdown 渲染（Telegram HTML、Slack mrkdwn）
internal/schedule/   提醒调度（JSON 持久化）
internal/gateway/    渠道调度与 HTTP API（httpapi / auth_api / kb_api / openai_api / grok_api、各平台适配器）
internal/metrics/    Prometheus 文本指标
internal/ratelimit/  令牌桶限流
internal/errs/       错误分类与用户文案映射
web/                 React + TypeScript + Vite 控制台；embed.go 通过 //go:embed all:dist 嵌入构建产物
scripts/smoke.py     端到端冒烟脚本
scripts/loadtest.py  并发压测脚本（RPS 与延迟分位）
deploy/              systemd 单元
```

## 测试

```bash
cd web && npm run build                  # 前端类型检查 + 构建
go vet ./... && go test -timeout 180s ./...
go test -race -timeout 300s ./...        # 需 CGO 与 C 编译器
python scripts/smoke.py --bin bin/magic-bot.exe
python scripts/loadtest.py --url http://127.0.0.1:8765/healthz -c 16 -n 500   # 可选压测
```

`scripts/smoke.py` 会启动真实二进制、假 OpenAI 服务与假钉钉接收端，覆盖鉴权与 RBAC、流式工具调用、多模态、内容审核、API Key、知识库、`/v1` 网关、配额、用量、审计、指标、安全头、钉钉签名回调与 `-check`。

## 已知限制

- **单实例 SQLite（暂无 PostgreSQL 适配器）**：数据层为本地 SQLite（WAL，最多 8 连接，写事务 `_txlock=immediate`），不支持多副本水平扩展。`internal/store` 的 SQL 直接使用 SQLite 方言（`?` 占位符、`AUTOINCREMENT`、`INSERT OR IGNORE`、`last_insert_rowid()` 等），尚未抽象方言层；多实例部署需先改造 `internal/store`（或外接 PostgreSQL 重写数据层）。单实例下请通过容器副本数与只读挂载做好备份。
- **多租户边界**：会话、Key、用量、记忆、审批、私有知识库、技能、例行任务、模板、动态 Bot、工作区、提醒与通知、发票与 OAuth 账号已按用户/团队隔离；配置文件中的 Bot、模型路由与静态 `api_key` 仍为全局共享。
- **计费**：在线支付目前仅支持 Stripe Checkout（需公网可达的 Webhook 地址与 `billing.payment` 配置），不支持支付宝/微信支付与自动续费；未配置时仍走待支付订单 + 管理员确认。退款依赖 Stripe 支付记录（`provider_ref` 以 `pi_` 开头），需要已结算订单。发票为网关内生成记录，不对接第三方税务开票系统。
- **邮箱与账号邮件**：SPF/DKIM/DMARC 校验基于内置解析器（支持 `ip4/ip6/a/include/redirect/all`、rsa-sha256 DKIM、DMARC `p=` 策略；不覆盖 Ed25519 DKIM、ARC、复杂 SPF 机制如 `mx`/`exists`/`ptr`）；仍为单一邮箱账号与 TLS（993/465/587）；未配置 SMTP 时邮箱验证、找回密码接口返回 501。
- **企业登录**：SAML 支持 HTTP-Redirect 请求与 HTTP-POST 断言、RSA-SHA1/256/384/512 签名与 Exclusive C14N 常用子集（不处理加密断言、Artifact 绑定与 XML 加密）；SCIM 仅实现 Users（含 filter/PATCH/软禁用）与只读空 Groups，不含 Bulk/ETag/Group 成员管理。
- **工作区与浏览器**：`shell_exec` 沙箱依赖 Linux 下的 `bwrap` 或 `firejail`，Windows/macOS 下退化为进程权限隔离（无 OS 级沙箱）；`browser_open` 需本机安装 Chrome/Edge/Chromium 才能执行 JavaScript，且只做页面渲染与正文提取，不做点击/登录等多步交互；初始请求与重定向受 SSRF 校验（默认拒绝私网/回环，可被 Bot 的 `allow_private_hosts` 放行），但渲染时页面脚本发起的子资源请求不经过该拦截。
- **知识库与 MCP**：向量检索使用内存 IVF 索引，索引在进程内缓存（2 分钟 TTL），大规模数据集首次查询需重建；MCP 支持 stdio / Streamable HTTP / 旧版 HTTP+SSE，MCP 工具调用默认纳入 `ask_first` 审批，但 server 连接建立本身仍不弹审批。
- **语音与文档**：依赖所配 provider 提供 OpenAI 兼容的 `audio/transcriptions`、`audio/speech`、`images/generations`；PDF 中文使用标准 CID 字体 `STSong-Light`（未嵌入字体文件，依赖阅读器自带 CJK 字体，主流阅读器/浏览器/WPS 均可显示，但极简 PDF 阅读器可能缺字）。
- **内容安全**：敏感词 + 启发式提示注入检测（中英文正则与零宽字符清理）与工具输出隔离可降低风险，但不能保证拦截所有越狱/注入；网页、知识库、邮件与 MCP 返回内容仍应视为不可信外部输入。
- **提醒**：控制台提醒与通知依赖进程内通知 Hub（重启后未读历史清空，提醒任务本身持久化在 JSON/SQLite 中）；离线用户上线后仅能看到最近 100 条。
- **平台联调**：各消息平台、真实模型、Stripe、OAuth/OIDC/SAML/SCIM 提供方未做长期压测与全量渗透测试，上线前请按实际租户验证。
