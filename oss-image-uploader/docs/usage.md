# CPA 生图接口接入指南

本文介绍如何通过 CPA 生图接口获取图片下载链接。开始前，请向[白名单管理员](../README.md#3-管理上传白名单)确认请求域名、可用模型、已授权的 API Key 和预期的下载主机名。插件部署见[配置说明](../README.md)。

下文的 `cpa.example.invalid`、`cdn.example.com` 和 `your-test-bucket` 均为占位值。示例使用测试前缀 `cpa-images/test/`，请按实际环境调整。

**快速接入**　在非流式生图请求的 JSON 顶层设置 `"upload_to_oss": true`。收到响应后，优先识别并使用图片下载链接。如果收到 Base64，由调用方解码并按需上传。不要为同一张图重新发起生图。

## 1. 接口与授权

| 项目 | 约定 |
| --- | --- |
| 请求 | `POST https://cpa.example.invalid/v1/images/generations` |
| 认证 | `Authorization: Bearer <CPA_API_KEY>`，使用已加入插件白名单的业务 Key，不要传 Hash |
| 请求与响应 | `Content-Type: application/json`，非流式 |
| 测试存储 | OSS，Bucket 为 `your-test-bucket`，对象键前缀为 `cpa-images/test/` |
| 调用方凭据 | 调用 CPA 只需要 CPA Key。直接使用下载链接无需 OSS AK/SK。调用方自行上传 Base64 图片时需具备目标存储的写入权限 |

CPA 先认证，再由插件校验当前 Key 对应的调用方标识。业务方无需传 `CallerScope`，也不能通过请求指定 Bucket、环境、文件名或有效期。联调前确认实际运行服务使用的 Key 已授权。更换 Key 后，请管理员刷新插件列表，在「编辑配置」中开启新 Key 对应的上传开关并保存。业务备注 `remark` 无需随请求传递。仅修改调用方的 .env 不会自动授权，不要在工单或群聊中贴出 Key。

## 2. 发起生图

模型、尺寸和数量仅为示例，请按实际开通的模型调整。执行一次会产生一次真实生图请求，成功时会写入测试目录。

```json
{
  "model": "gpt-image-2",
  "prompt": "画一幅清晨山谷日出的水彩插画，不要文字",
  "n": 1,
  "size": "1024x1024",
  "upload_to_oss": true
}
```

| 字段 | 类型 | 调用约定 |
| --- | --- | --- |
| `model` | string | 选择 CPA 已开通的生图模型，示例为 `gpt-image-2` |
| `prompt` | string | 生图描述，按模型要求填写 |
| `n` | integer | 示例生成 1 张，多图能力取决于模型 |
| `size` | string | 示例为 `1024x1024`，可选尺寸取决于模型 |
| `upload_to_oss` | boolean | 仅 JSON 布尔值 `true` 启用上传。省略或传 `false` 时返回普通生图结果 |
| `stream` | boolean | 省略或传 `false`。流式响应不做 OSS 转换 |
| `response_format` | string | 建议省略。单独传 `"url"` 不会启用插件，上游已返回普通链接时插件不会抓取转存 |

注意把开关放在请求体顶层。字符串 `"true"`、数字 `1` 和 `null` 都不会开启上传。如果 SDK 只序列化标准字段，请检查最终发出的 JSON 是否保留该布尔字段。插件不处理图片编辑或聊天请求。

### cURL 联调

在 Bash 或 Zsh 中运行。请先设置 `CPA_HOST` 为可信的接口主机名（不含协议、端口或路径），通过安全配置注入环境变量 `CPA_API_KEY`，值只包含密钥本身。示例使用 curl 7.55+ 和 jq，跳过代理，将响应存入权限受限的临时目录，只输出状态和字段名。

```bash
: "${CPA_HOST:?请先设置接口主机名}"
: "${CPA_API_KEY:?请先设置 CPA_API_KEY}"
workdir=$(mktemp -d) || exit 1
printf 'Authorization: Bearer %s\n' "$CPA_API_KEY" |
  curl --noproxy '*' --silent --show-error \
    --connect-timeout 10 --max-time 300 \
    --header @- --header 'Content-Type: application/json' \
    --data '{"model":"gpt-image-2","prompt":"画一幅清晨山谷日出的水彩插画，不要文字","n":1,"size":"1024x1024","upload_to_oss":true}' \
    --output "$workdir/response.json" \
    --write-out 'HTTP %{http_code} | %{time_total}s | %{size_download} bytes\n' \
    "https://${CPA_HOST}/v1/images/generations"
jq '{top_level: keys, count: (.data // [] | length), fields: [.data[]? | keys], error_code: .error.code}' "$workdir/response.json"
```

这里的 300 秒是客户端联调超时示例，包含排队、生图、上传和响应传输。插件默认的 60 秒仅限制整批 OSS 上传阶段。客户端的响应大小限制应能容纳整批 Base64 图片。

## 3. 处理响应

### 上传成功 · HTTP 200

以下为 0.0.4 配置公开域名时的示例响应。对象键仅用于说明。

```json
{
  "created": 1735689600,
  "model": "gpt-image-2",
  "background": "opaque",
  "output_format": "png",
  "quality": "low",
  "size": "1024x1024",
  "safety_identifier": null,
  "usage": {
    "input_tokens": 20,
    "input_tokens_details": {"image_tokens": 0, "text_tokens": 20},
    "output_tokens": 196,
    "output_tokens_details": {"image_tokens": 196, "text_tokens": 0},
    "total_tokens": 216
  },
  "data": [
    {
      "generation_id": "89c45431-1b54-4ef4-b2de-9d03891dc123",
      "url": "https://cdn.example.com/cpa-images/test/2026/12/25/550e8400-e29b-41d4-a716-446655440000.png"
    }
  ]
}
```

同一图片同时含有多个来源时，优先使用有效的 `b64_json`，否则尝试 `url` 中的 Base64 Data URI。普通外部 URL 不会被抓取。成功转换后，图片顺序不变。调用方只需读取 `data[i].url`，不要根据响应字段数量判断是否成功。

| 原始字段 | 成功转换后的行为 |
| --- | --- |
| `data[i].b64_json` 或 `data[i].url` 中的 Base64 Data URI | 图片写入 OSS，返回 `data[i].url` 下载链接，响应中不含 `b64_json` |
| `data[i].encrypted_edit_state` | 插件跳过该字段的内容解码，改写成功时不返回、不保存。整批回退时原响应可能仍含此字段 |
| 其他顶层字段和图片项字段 | 原样保留上游提供的值，包括 `usage`、`generation_id`、空值和扩展字段。缺失的字段不会补齐 |

**日志和编辑状态**　[插件日志](../README.md#查看调用日志)记录客户端指纹、业务备注、授权结果、请求标识、对象键、字节数、耗时和是否回退，不记录图片正文、签名链接或编辑状态。需要编辑状态时，请在首次生成时省略 `upload_to_oss`，并确保上游支持返回该字段。上传回退时原响应可能含有这两个大字段，避免将响应正文写入日志。

**如何使用链接**

- 将完整 URL 交给业务方直接 GET。无需再次下载上传，不要向 OSS 转发 CPA 的 Authorization 请求头。
- 公开 CDN 地址使用普通斜杠，不带签名参数。任何拿到地址的人都可以读取公开图片，无签名到期时间。保留原始 URL 与查询串，避免替换斜杠、重新编码、拼接参数或让框架再次编码。
- 未配置公开域名时返回 OSS 签名链接，路径可能包含 `%2F`，默认签名有效期为 3600 秒，实际以签名参数和凭据有效期为准。链接过期不代表对象已被删除。长期引用可保存 Bucket 和对象键，由已有授权的业务服务按需重新签名。插件未提供续签接口。
- 提取对象键时先核对 HTTPS 和完整主机名，仅对 URL 的路径解码一次，去掉开头的一个 `/`。示例对象键为 `cpa-images/test/2025/01/01/550e8400-e29b-41d4-a716-446655440000.png`。不要把查询串存入对象键。

### 返回上游图片数据 · HTTP 200

插件回退时保留整批图片和上游字段，并在顶层增加 `oss_upload`。成功改写时不增加此字段。遇到回退时，使用已返回的图片，不要重新生图。以下示例已截短 Base64。

```json
{
  "data": [{"b64_json": "iVBORw0KGgo..."}],
  "oss_upload": {
    "status": "fallback",
    "code": "upload_timeout",
    "message": "OSS 上传超时，请使用返回的原图，无需重新生图。",
    "request_id": "example-request-id"
  }
}
```

按 `oss_upload.code` 判断原因，使用 `request_id` 关联 CPA 日志中的 `request`。不要解析提示文案做业务判断。

| code | 含义 |
| --- | --- |
| `upload_failed` | OSS 上传失败 |
| `upload_timeout` | 上传超时 |
| `credentials_expired` | 临时凭据已过期或剩余有效期不足 |
| `sign_failed` | 已上传但下载链接签名失败 |
| `invalid_image` | 图片数据异常或格式不支持 |
| `external_url` | 上游返回普通链接，插件不抓取 |
| `plugin_unavailable` | 响应处理时插件配置不可用 |

非 JSON 对象、缺少 `data` 或已有 `error`、`oss_upload` 的响应，回退时原样透传，不覆盖已有字段。未开启上传时不增加诊断信息。

**不能只判断 HTTP 200 或 `url` 非空。** 业务服务建议按下面的顺序处理，尤其要先区分 Data URI 和 HTTPS 链接。

| 判断条件 | 业务动作 |
| --- | --- |
| HTTP 非 200 | 进入错误处理，不按图片解析 |
| `data` 缺失、为空或结构错误 | 记录响应异常，不返回空链接 |
| 每项均为预期的图片下载 URL | 按原顺序直接使用 URL，跳过本地解码和上传 |
| 含 `b64_json` 或 `url` 以 `data:image/` 开头 | 由调用方解码图片并按需上传。Data URI 只解码逗号后的 Base64 内容 |
| 普通外部链接或混合结果 | 按业务规则校验和处理，不能视为已写入 `your-test-bucket`，不要自动抓取陌生地址 |

插件支持 PNG、JPEG 和 WebP。多图按整批返回，任何一项处理失败都不会返回部分替换的结果。已上传的对象可能存在，重试生图可能生成另一张图片并重复计费。

### Java 接入示例

以下片段使用 Java 11+ 和 Jackson。构造请求时设置上传开关，收到响应后先判断整批图片是否均为预期的公开 CDN 链接。以下示例限定测试目录，正式环境应将路径前缀调整为 `/cpa-images/prod/`。

```java
// requestBody 是表示生图请求体的 ObjectNode。
requestBody.put("upload_to_oss", true);
```

```java
import com.fasterxml.jackson.databind.JsonNode;
import java.net.URI;

final class CpaImageResult {
    static boolean isTestOssBatch(JsonNode root, String expectedHost) {
        if (root == null) return false;
        JsonNode data = root.path("data");
        if (!data.isArray() || data.size() == 0) return false;
        for (JsonNode item : data) {
            String raw = item.path("url").asText("");
            if (!raw.startsWith("https://")) return false;
            try {
                URI uri = URI.create(raw);
                if (!expectedHost.equals(uri.getRawAuthority())
                        || !uri.getRawPath().startsWith("/cpa-images/test/")
                        || !uri.normalize().equals(uri)
                        || uri.getRawPath().contains("%")
                        || uri.getRawQuery() != null || uri.getRawFragment() != null) {
                    return false;
                }
            } catch (IllegalArgumentException e) {
                return false;
            }
        }
        return true;
    }
}
```

从可信配置读取下载主机名 `expectedHost`（不含协议与路径），不要从响应中获取该值。HTTP 200 且 `CpaImageResult.isTestOssBatch(root, expectedHost)` 为真时，遍历 `root.path("data")`，直接取每项的 `item.path("url").asText()` 原值。为假时按上表区分原始图片、外部链接和异常。切换环境时同步确认实际对象键前缀。

## 4. 鉴权失败与重试

已通过 CPA 认证，但插件未匹配到授权标识时，返回 HTTP 403。该请求在调用模型前终止。

```json
{
  "error": {
    "message": "当前 API Key 未开启 OSS 上传权限，请联系管理员在插件配置中授权。",
    "type": "permission_error",
    "code": "oss_upload_forbidden",
    "reason": "upload_disabled",
    "request_id": "example-request-id"
  }
}
```

`error.reason` 区分当前 Key 未获授权（`upload_disabled`）、未匹配到客户端（`unknown_caller`）、缺少身份或请求标识（`missing_identity`）及授权配置不可用（`config_unavailable`）。向管理员提供 `error.request_id`，无需发送密钥。

| 现象 | 处理建议 |
| --- | --- |
| CPA 返回 401 | 检查 Bearer 格式、密钥是否有效及运行环境是否正确 |
| CPA 返回 403 且错误码为 `oss_upload_forbidden` | 联系 CPA 管理员核对白名单，不要自动删除开关重试 |
| 其他非 200 响应 | 保留 CPA 或上游错误语义，按业务策略处理 |
| 请求超时或连接中断 | 生成结果可能已产生，先根据业务请求号排查，避免盲目重发 |
| 下载 OSS 时返回 403 | 检查 CDN 目录授权和路径编码。签名模式还需检查参数及有效期。不要重新生图来刷新签名 |

日志建议记录业务请求号、HTTP 状态、耗时、图片数量、响应类型和错误码。不要记录完整请求头、签名 URL、Base64 或原始响应体。

## 5. 联调验收与回退

先将环境变量 `OSS_DOWNLOAD_HOST` 设置为可信的完整下载主机名（此处为 `cdn.example.com`）。用下面的 Python 3 片段读取上一步 cURL 返回的单张图片，直连校验下载。仅用于联调，正式业务无需执行这次 GET。校验使用原始路径和查询串，不携带 CPA 密钥，不跟随重定向。

```bash
python3 - "$workdir/response.json" <<'PY'
import http.client
import os
import json
import sys
from urllib.parse import urlsplit

with open(sys.argv[1], encoding="utf-8") as f:
    result = json.load(f)
data = result.get("data")
if not isinstance(data, list) or len(data) != 1 or not isinstance(data[0], dict):
    sys.exit("未收到单图结果，请核对 CPA 状态和响应结构")
u = urlsplit(data[0].get("url") or "")
host = os.environ.get("OSS_DOWNLOAD_HOST")
if not host:
    sys.exit("请先设置 OSS_DOWNLOAD_HOST")
if (u.scheme != "https" or u.netloc != host
        or not u.path.startswith("/cpa-images/test/")
        or u.query or u.fragment or "%" in u.path or ".." in u.path):
    sys.exit("未命中测试图片下载链接，请按原响应处理")
conn = http.client.HTTPSConnection(host, timeout=30)
try:
    conn.request("GET", u.path)
    res = conn.getresponse()
    mime = res.getheader("Content-Type", "").split(";")[0]
    size = len(res.read())
    print("OSS GET", res.status, mime, size, "bytes")
    if res.status != 200 or mime not in ("image/png", "image/jpeg", "image/webp") or not size:
        sys.exit("图片下载校验失败")
finally:
    conn.close()
PY
```

校验完成后，在同一终端删除本次临时响应文件。

```bash
rm -- "${workdir:?}/response.json" && rmdir -- "$workdir"
```

| 验收场景 | 预期 |
| --- | --- |
| 授权 Key + 布尔值 `true` | 收到图片下载 URL，GET 200，上游提供的元数据保留，图片项不含 `b64_json` 和 `encrypted_edit_state` |
| 省略开关或传 `false` | CPA 返回普通生图结果，插件不上传图片 |
| 未授权但有效的 CPA Key + `true` | HTTP 403，错误码为 `oss_upload_forbidden` |
| 用两类 Base64 响应做本地模拟（将截短内容换成有效图片） | 调用方解码图片，不重复请求模型 |
| 多图返回 | 所有项按原顺序处理，不只取第一张 |

调用方可按请求选择是否上传。省略 `upload_to_oss` 或传入布尔值 `false` 即可关闭本次请求的 OSS 上传，无需调整 CPA 全局配置。
