# oss-image-uploader

[版本 0.0.4](CHANGELOG.md)。该插件在 CLIProxyAPI 返回生图结果前，将 Base64 图片通过 OSS 传输加速上传，再把公开 CDN 链接或短期 OSS 签名链接交给调用方。适合希望减少生图响应体积、避免调用方重复上传的场景。

**只需要调用接口？** 请看[调用说明](docs/usage.md)，其中包含 cURL、Java、下载验证和回退示例。

## 工作方式

1. 仅处理非流式 `POST /v1/images/generations`。请求体顶层的 `upload_to_oss` 必须是布尔值 `true`。省略该字段或传入 `false` 时，插件不上传图片。
2. 插件在转发前从请求中去掉 `upload_to_oss`，按宿主提供的 `CallerScope` 校验白名单。未授权请求返回 HTTP 403，包含拒绝原因和请求标识。通过后由宿主正常调用模型。
3. 对 HTTP 200 响应，整批检查 `data[].b64_json` 或 `data[].url` 中的 Base64 Data URI。支持 PNG、JPEG、WebP，优先使用有效的 `b64_json`，否则尝试 `url` 中的 Base64 Data URI。插件不抓取外部链接。
4. 全部上传并生成链接后，按原顺序返回 `data[].url`。图片项不含 `b64_json` 和 `encrypted_edit_state`，其余字段按上游值保留，包括 `usage` 和 `generation_id`。上传失败时保留 HTTP 200 和整批原图，在响应中补充 [`oss_upload` 回退信息](docs/usage.md)。已经写入的对象可能保留。

响应拦截阶段声明 `response_interceptor_omit_request_bodies`，宿主省略原始请求正文和转发请求正文。请求拦截阶段仍读取上传开关，响应阶段仍接收图片数据。调用方无需调整参数。

改写期间，插件通过 `UnmarshalNoCopy` 只读引用原始响应中的 JSON 字段，避免逐层复制 `data` 和图片内容。对 `encrypted_edit_state` 只扫描 JSON 边界，不解码或复制字段值。上游仍可能传输该字段，整批回退时原始响应保持完整。

## 运行配置

### 1. 准备 OSS

在目标 Bucket 上启用传输加速。按环境为插件凭据授权，通常只需将 `oss:PutObject` 和 `oss:GetObject` 限定到目标 Bucket 的 `cpa-images/test/*` 或 `cpa-images/prod/*`。测试凭据不要授予生产前缀权限。无需开启公共读。

对象键为 `cpa-images/{env}/{yyyy}/{MM}/{dd}/{uuid}.{ext}`，日期按 UTC+8 计算。签名过期不会自动删除对象，请单独配置所需的保留策略。

### 2. 提供插件配置

默认读取 `/CLIProxyAPI/plugins/oss-image-uploader/.env`。如需更换路径，在 CPA 宿主进程环境中设置 `CPA_OSS_CONFIG_PATH`，值为容器内可见的文件路径。未设置或为空时使用默认路径。请勿将这个变量写入插件的 `.env`。

文件必须是仅所有者可访问的普通文件，建议权限 `0600`。容器部署时可只读挂载该文件。仅当选定文件不存在时，才读取进程环境中的 OSS 配置。文件与环境变量不合并，权限不安全或格式错误时注册失败。

在插件源码目录执行以下命令。将 `CPA_HOME` 设为部署机上的 CPA 项目根目录，已有配置请直接编辑。

```sh
install -d -m 0700 "${CPA_HOME:?}/plugins/oss-image-uploader"
(umask 077; set -C; grep '^CPA_OSS_' .env.example > "$CPA_HOME/plugins/oss-image-uploader/.env")
```

按下表填写后再挂载。专用文件使用每行一个 `KEY=value`，不加引号或 `export`。只填写 OSS 相关配置。业务 Key 在 CPA 原生面板管理，不要将 CPA 管理密钥写入此文件。

| 变量 | 要求 | 用途 |
| --- | --- | --- |
| `CPA_OSS_ENV` | 必填 | `test` 或 `prod`，决定对象前缀 |
| `CPA_OSS_BUCKET` | 必填 | 已启用加速的 Bucket 名称，不含域名 |
| `CPA_OSS_REGION` | 必填 | Bucket 的实际地域 ID，不含 `oss-` 前缀 |
| `CPA_OSS_ACCESSKEY_ID`、`CPA_OSS_ACCESSKEY_SECRET` | 必填 | 仅限目标前缀的凭据 |
| `CPA_OSS_SECURITY_TOKEN`、`CPA_OSS_SECURITY_TOKEN_EXPIRATION` | STS 时必填 | 令牌和 RFC3339 到期时间，过期前需更换并重新加载 |
| `CPA_OSS_SIGN_TTL_SECONDS` | 默认 3600 | 下载链接有效秒数，最大 604800，受临时凭据剩余时间限制 |
| `CPA_OSS_UPLOAD_TIMEOUT_SECONDS` | 默认 60 | 整批图片共享的上传超时秒数 |
| `CPA_OSS_UPLOAD_ENDPOINT` | 可省略 | 仅接受 `https://oss-accelerate.aliyuncs.com` |
| `CPA_OSS_PUBLIC_HOST` | 可省略 | 可信 CDN 完整主机名，如 `cdn.example.com`。配置后返回公开 HTTPS 链接，任何持有链接的人都可读取，签名有效期不适用。需在 CDN 单独授权对应对象路径。留空使用 OSS 签名。 |
| `CPA_OSS_DOWNLOAD_ENDPOINT` | 可省略 | 仅接受 `https://oss-<region>.aliyuncs.com`，默认从地域推导 |

文件中的 OSS 变量应使用统一的 `<前缀>_OSS_` 格式，建议使用上表的 `CPA_OSS_`。进程环境变量必须使用 `CPA_OSS_`。修改文件后重新加载插件，修改进程环境后重启宿主。

### 3. 管理上传白名单

1. 在 CPA **配置面板 → 客户端 API 密钥** 中创建并保存业务 Key。
2. 进入 **插件管理 → 刷新 → oss-image-uploader → 编辑配置**。按客户端序号、脱敏 Key 和指纹找到对应开关，开启后可在下方的 `remark` 填写业务备注，点击 **保存**。
3. 撤销时关闭对应开关并保存。新请求立即按新配置校验，已开始的上传和已签发的链接不受影响。

**增删与换 Key**　CPA 重载后自动更新可选项，已打开的编辑框不会同步更新。关闭编辑框，点击插件管理的「刷新」再打开。新 Key 默认关闭，排序和相同尾号不影响授权。删除客户端 Key 后无法继续认证，但保留的开关和备注会在重新添加完全相同的 Key 时恢复。永久撤销请先关闭开关并保存，再删除客户端 Key。

**配置来源**　插件注册和重载时读取宿主 `config.yaml` 的 `access.api-keys`。默认路径为 `/CLIProxyAPI/config/config.yaml`，其他路径请通过宿主进程环境变量 `CPA_CONFIG_PATH` 指定。确保进程有读取权限。读取失败或未开启任何开关时拒绝插件上传，普通生图不受影响。

**保存内容**　`plugins.configs.oss-image-uploader` 按指纹保存布尔开关和 `remark · <指纹>`。备注用于面板展示和授权日志，不参与鉴权，也不读取浏览器本地名称。插件用完整的 `CallerScope` 匹配请求。明文 Key 存放在宿主客户端列表中，配置与备份请限制访问，不要提交到 Git。

本机 `.env` 中的 `CPA-API-KEY` 仅供调用脚本使用。上传权限由 CPA 插件配置中的开关决定。

## 构建与部署

读取 OSS 配置的 Go 测试统一用 `t.TempDir()` 隔离文件路径，环境变量用例指向临时目录中不存在的文件。测试无需部署凭据。

以下命令在插件目录执行。使用 [go.mod](go.mod) 指定的 Go 工具链、C 编译器和支持对应插件 ABI 的宿主。当前依赖 CLIProxyAPI SDK `v8.1.37`（ABI 1，RPC Schema 16），请使用支持 Schema 16 的宿主。在与目标系统、架构及 libc 兼容的 Linux 环境执行：

```sh
go test -race ./...
go vet ./...
go test -run '^$' -bench '^BenchmarkRewriteEditState$' -benchmem ./internal/plugin
CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' -buildmode=c-shared -o oss-image-uploader.so ./cmd
```

基准测试固定图片内容，分别使用 0、1、4 MiB 的模拟编辑状态。对比 `B/op` 可观察单次改写分配的字节数。测试不调用上游或 OSS，也不测量宿主进程峰值内存。

部署目录与 Compose 文件同级，宿主配置和插件文件分开放置。

```text
├── docker-compose.yml
├── config/
│   └── config.yaml
└── plugins/
    ├── oss-image-uploader.so
    └── oss-image-uploader/
        └── .env
```

1. 在 CPA 的 `config/config.yaml` 中启用插件，并指定扫描目录。将以下配置合并到宿主配置中。

   ```yaml
   plugins:
     enabled: true
     dir: /CLIProxyAPI/plugins
     configs:
       oss-image-uploader:
         enabled: true
         priority: 1
   ```

2. 将编译好的 `oss-image-uploader.so` 放在 `plugins/` 根目录。CPA 不递归扫描插件名子目录。`plugins/oss-image-uploader/.env` 只存放 OSS 配置，权限设为 `0600`。
3. 将以下内容保存为 `docker-compose.yml`。示例假设已有完整的 CPA 配置文件，包含 `access.api-keys` 和上游配置。服务仅绑定本机端口。

   ```yaml
   services:
     cli-proxy-api:
       image: eceasy/cli-proxy-api:v8.1.37
       restart: unless-stopped
       command: ["./CLIProxyAPI", "--config", "/CLIProxyAPI/config/config.yaml"]
       environment:
         CPA_CONFIG_PATH: /CLIProxyAPI/config/config.yaml
       ports:
         - "127.0.0.1:8317:8317"
       volumes:
         - ./config:/CLIProxyAPI/config
         - ./plugins:/CLIProxyAPI/plugins:ro
         - ./auths:/root/.cli-proxy-api
         - ./logs:/CLIProxyAPI/logs
   ```

   `--config` 指定 CPA 启动时读取的文件，`CPA_CONFIG_PATH` 只控制插件读哪份文件。沿用官方 Compose 单文件挂载 `./config.yaml:/CLIProxyAPI/config.yaml` 时，将两处路径都改为 `/CLIProxyAPI/config.yaml`，并保留插件目录挂载。插件只读取本地 YAML 中的 `access.api-keys`，请勿把上游厂商密钥放到该列表。

4. 在 Compose 项目目录执行 `docker compose up -d`，在管理面板确认插件已注册并启用，按[白名单说明](#3-管理上传白名单)授权客户端。
5. 按[调用说明](docs/usage.md)验证授权上传、未授权拒绝和普通生图。对下载链接执行 GET，检查下载状态、图片类型和内容。

## 本地脚本

使用 Python 3.10+ 标准库。只有性能测试需要 [地址模板](config/config.yaml.tpl)，Go 插件不读取该文件。

```sh
cp -n config/config.yaml.tpl config/config.yaml
cp -n .env.example .env
chmod 600 .env
```

替换两份本地文件中的示例值。地址文件采用 YAML 兼容的 JSON 写法，请保留双引号、逗号和花括号，不添加注释。脚本直接连接 HTTPS 443，不读取代理环境变量。

| 地址字段 | 填写内容 |
| --- | --- |
| `cpa_host` | 可信的接口主机名，不含协议、端口或路径 |
| `cpa_path` | 生图路径，通常为 `/v1/images/generations` |
| `oss_bucket` | 与 `.env` 一致的测试 Bucket |
| `oss_endpoint_host` | 普通公网 OSS 主机名，不含协议和 Bucket 前缀 |

以下命令会真实生图并写入测试目录，可能产生模型、传输及存储费用。使用专用测试凭据，设置 `CPA_OSS_ENV=test`。本机基线上传脚本不支持 STS。

| 命令 | 行为 |
| --- | --- |
| `python3 -B scripts/baseline.py --oss-env test` | 请求生成一张图片，由本机解码，通过 OSS 普通公网域名上传并回读校验 |
| `python3 -B scripts/compare.py BA` | 依次测试插件上传（B）和调用方上传（A）。每个字母一次请求，失败时停止 |

对比时以请求发出至取得可用链接的耗时为准，下载单独计时。记录保存在 `scripts/.runs/`，含地址、对象键和时间信息，不要直接公开。

## 查看调用日志

在 CPA 开启文件日志（`observability.logs.logging-to-file: true`）后，进入 **日志查看**，清空路径和状态码筛选，搜索 `oss-image-uploader`。插件通过 `host.log` 写入 CPA 日志，同时保留容器标准错误输出。宿主回调不可用时可查看容器日志。

- 对于已通过 CPA 认证、非流式且 `upload_to_oss: true` 的生图请求，搜索 `auth=allowed` 或 `auth=denied` 查看插件授权结果。授权通过不代表上游生图或上传成功。普通生图及被 CPA 提前拦截的请求没有此记录。
- `fingerprint` 与开关旁的指纹一致，`remark` 取自当时的插件配置。找不到对应客户端时两项为空。备注对日志读者可见，只填业务名称。超过 256 字节或命中客户端密钥、链接等敏感特征的备注显示为 `[redacted]`。
- 复制 `request` 的值搜索同一请求的授权、上传、签名和响应改写记录。`fallback=true` 表示未改写为下载链接，`reason` 记录回退原因。

## 常见问题

| 现象 | 检查项 |
| --- | --- |
| 插件未注册 | 在容器日志搜索 `oss-image-uploader` 和 `config_failed`，按 `method`、`category` 和 `reason` 排查注册或重载失败。若没有记录，检查动态库 ABI。不要使用 UPX 压缩动态库 |
| 403 且错误码为 `oss_upload_forbidden` | 检查客户端 Key 对应的上传开关和宿主配置文件读取权限 |
| HTTP 200 返回 Base64 | 检查布尔开关、是否非流式、插件注册状态和 `fallback` 日志 |
| 上传慢或回退 | 用请求 ID 关联 `put_us`、`sign_us` 和 `rewrite_us`。总转换时间包含上传与签名，不能直接相加 |
| 签名 GET 失败 | 检查凭据权限、过期时间及是否改写了原始 URL 中的 `%2F` 或查询串 |
