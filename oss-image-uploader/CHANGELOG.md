# 更新日志

## 0.0.4 · 2026-12-28

- HTTP 403 保留 `oss_upload_forbidden`，增加拒绝原因、中文处理建议和请求标识。
- 上传回退时保留 HTTP 200 和整批原图，新增顶层 `oss_upload` 诊断信息。日志记录回退原因。成功响应结构不变。
- 优先使用有效的 `b64_json`，其次使用 Base64 Data URI。普通外部 URL 不再阻止有效 Base64 图片上传。
- 补充 Compose 启动示例，说明如何让 CPA 和插件读取同一份客户端密钥配置。

## 0.0.3 · 2026-12-28

- CLIProxyAPI SDK 升级至 `v8.1.37`，插件注册使用 RPC Schema 16，原生 ABI 为 1。
- 响应拦截阶段通过 `response_interceptor_omit_request_bodies` 省略 `OriginalRequest` 和 `RequestBody`，减少请求正文的重复传递。生图调用参数、白名单、上传方式和返回格式保持不变。
- 改写图片响应时只读引用原始 JSON，跳过 `encrypted_edit_state` 内容解码和复制，减少大图响应的内存分配。新增编辑状态内存基准测试和上传失败时的原响应完整性测试。

## 0.0.2 · 2026-12-28

- 新增可选配置 `CPA_OSS_PUBLIC_HOST`。配置后返回公开 HTTPS 图片链接，保留对象键中的斜杠，不带签名和过期参数。未配置时返回限时 OSS 签名链接。
- 上传仍使用 OSS 传输加速。调用示例和对比脚本支持公开链接下载校验。

## 0.0.1 · 2026-12-25

### 生图与 OSS

- 非流式 `POST /v1/images/generations` 支持 `upload_to_oss`。传入布尔值 `true` 启用上传，省略或传入 `false` 时由 CPA 直接返回生图结果。
- 支持 PNG、JPEG 和 WebP 图片，接受 `b64_json` 和 Base64 Data URI。插件通过 OSS 传输加速上传，按图片顺序返回限时有效的签名 GET 链接。
- 上传成功时，图片项包含 `url`，不含 `b64_json` 和 `encrypted_edit_state`。保留上游提供的 `generation_id`、`usage`、模型信息及其他扩展字段。
- 多图请求按整批处理。任一图片校验、上传或签名失败时，调用方收到完整的上游响应。已写入 OSS 的对象可能保留。

### 调用方授权

- 在 CPA 插件「编辑配置」中按脱敏 Key 和指纹选择客户端，使用 `remark` 标注业务。每个客户端独立授权，默认关闭。
- 保存后按完整的 `CallerScope` 校验上传权限。未授权请求在调用模型前返回 HTTP 403，错误码为 `oss_upload_forbidden`。
- 客户端列表随 CPA 配置重载更新。面板刷新方式与撤销步骤见[管理上传白名单](README.md#3-管理上传白名单)。

### 部署与配置

- 动态库位于 `plugins/oss-image-uploader.so`。OSS 配置默认读取 `/CLIProxyAPI/plugins/oss-image-uploader/.env`，可通过 `CPA_OSS_CONFIG_PATH` 指定文件。文件不存在时读取进程环境变量。
- 支持测试和生产对象前缀、整批上传超时、签名有效期和 STS 临时凭据。签名有效期受凭据到期时间限制。
- [配置与部署](README.md#运行配置)说明 OSS 权限、文件权限、目录挂载和构建步骤。

### 日志与测试

- CPA「日志查看」和容器日志记录客户端指纹、业务备注、授权结果、OSS 对象键、图片大小、上传与签名耗时、响应体大小和回退状态。可按请求 ID 关联各阶段记录。
- 注册或重载失败时记录 OSS 配置错误类别和原因码。日志不包含明文 API Key、图片正文、编辑状态或完整签名 URL。
- Go 测试使用临时目录隔离 OSS 配置。提供调用方标识计算、基线测试和 A/B 直连对比脚本。[调用说明](docs/usage.md)包含 cURL、Java 示例及签名下载验证。
