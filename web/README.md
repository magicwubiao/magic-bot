# Magic Bot Web Console

React 19 + TypeScript + Vite 控制台，视觉参考 Grok：深色近黑画布、炭灰卡片、胶囊按钮与圆角输入框，支持明暗主题切换（`localStorage` 记忆）与移动端抽屉导航。生产构建产物输出到 `web/dist`，由 Go 通过 `web/embed.go`（`//go:embed all:dist`）嵌入单二进制。

## 开发

```bash
# 终端 1：启动后端（默认 127.0.0.1:8765）
go run ./cmd/magic-bot -config config.json

# 终端 2：启动 Vite 开发服务器（5173，代理 /api /v1 /metrics /healthz 到 8765）
cd web
npm install
npm run dev
```

## 构建

```bash
cd web
npm ci
npm run build    # 先 tsc --noEmit 再 vite build → web/dist
```

改动前端后需重新 `npm run build`，再执行 `go build ./cmd/magic-bot` 以更新嵌入产物。

## 目录

- `src/api.ts`：fetch 封装（Cookie 同源、JSON/FormData/Blob、错误解析）
- `src/context.ts`：`AppContext`（当前用户、toast、导航、Bot 列表）
- `src/nav.tsx`：分组侧边栏导航与页面标题
- `src/components/`：`Layout`（可折叠侧边栏、主题切换、移动端抽屉）、`Logo`（Grok 风格斜杠圆环标识）、`Charts`（SVG 柱状图）
- `src/pages/`：`AuthPage`、`OverviewPage`、`ChatPage`、`GroupPage`、`KBPage`、`SkillsPage`、`RoutinesPage`、`ApprovalsPage`、`MediaPage`、`ConnectorsPage`、`TemplatesPage`、`KeysPage`、`UsagePage`、`TeamPage`、`AdminPage`
- `src/styles.css`：设计变量（`--bg/--panel/--border/--accent/...`，`:root[data-theme="light"]` 为浅色主题）与全部样式（无外部资源，兼容 CSP）
- `public/`：PWA 静态文件（`icon.svg`、`manifest.webmanifest`、`sw.js`；服务端对应路由提供相同内容）
