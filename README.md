# ReeveGo-API-Catalog

独立的云厂商 API 元数据离线知识快照构建仓库，配合 [Reeve-Go](https://github.com/SyncMein/ReeveGo) `docs/5.8` 使用。

- **解耦主程序**：避免定时快照 Release 干扰 Reeve-Go 软件版本与自升级检测。
- **纯 Go 零 CGO**：使用 `modernc.org/sqlite` 构建带 FTS5 倒排索引的独立只读库 `cloud_api_docs.db`。
- **安全边界**：构建器仅访问 `manifests/sources.json` 中固定白名单 HTTPS host、禁用环境代理、限制响应体大小、`$ref` 展开上限 4 层并拦截循环引用；输出附带 `manifest.json` 与 `SHA256SUMS`。
- **文档不授权执行**：元数据里的 `read_only_hint` 与 `calling_hint` 仅供检索与调用提示，绝不替代 Reeve-Go 侧精确白名单与审批门禁。

## 目录结构

- `manifests/sources.json` — 上游白名单源与产品/版本清单（默认启用阿里云 `ESA` / `ECS` / `Alidns`）
- `internal/schema/` — 中立数据模型、驼峰拆词器、JSON 截断与摘要工具
- `internal/fetch/` — 受控 HTTPS 拉取器（禁环境代理、固定 host、禁跨主域重定向）
- `internal/adapter/aliyun/` — 阿里云 OpenAPI Meta v1 适配器（含 `$ref` 预展开与 ACS3 `calling_hint`）
- `internal/adapter/cloudflare/` — Cloudflare OpenAPI v3 适配器（含 `$ref` 预展开与防循环）
- `internal/adapter/aws/` — AWS Smithy JSON AST v2 适配器（含嵌套 Shape 展开）
- `internal/index/` — `cloud_api_docs.db` SQLite + FTS5 构建器与只读查询 helper
- `cmd/catalog-build/` — 快照构建 CLI（输出 `cloud_api_docs.db`、`cloud_api_docs.db.gz`、`manifest.json`、`SHA256SUMS`）
- `.github/workflows/build-catalog.yml` — 每日定时测试、构建与 Release 发布流水线

## 本地使用

```bash
# 运行全部离线单元测试
go test -v ./...

# 在线构建快照（需可访问 api.aliyun.com）
go run ./cmd/catalog-build -config manifests/sources.json -out dist
```
