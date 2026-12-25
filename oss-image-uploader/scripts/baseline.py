#!/usr/bin/env python3
"""Measure the pre-plugin CPA -> local decode -> public OSS baseline.

Standard library only. HTTP connections bypass proxy environment variables.
The local run JSON contains object keys for orphan cleanup; it is ignored by Git.
It never contains the API key, OSS secret, prompt text, or signed URL.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import hmac
import http.client
import json
import os
import re
import ssl
import sys
import time
import uuid
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from email.utils import formatdate
from pathlib import Path
from urllib.parse import quote

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_ENV_FILE = ROOT / ".env"
RUN_DIR = Path(__file__).resolve().parent / ".runs"
CONFIG_FILE = ROOT / "config" / "config.yaml"
BEIJING_TZ = timezone(timedelta(hours=8))
PROMPT_PROFILE = "fixed-mountain-sunrise-v1"
PROMPT = (
    "A minimal flat illustration of a mountain sunrise, clear geometric shapes, "
    "soft warm colors, no text."
)

IMAGE_TYPES = {
    "png": ("image/png", b"\x89PNG\r\n\x1a\n"),
    "jpg": ("image/jpeg", b"\xff\xd8\xff"),
    "webp": ("image/webp", b"RIFF"),
}


class BenchmarkError(RuntimeError):
    pass


@dataclass(frozen=True)
class Config:
    cpa_host: str
    cpa_path: str
    oss_bucket: str
    oss_endpoint_host: str

    @property
    def oss_host(self) -> str:
        return f"{self.oss_bucket}.{self.oss_endpoint_host}"


def load_config(path: Path = CONFIG_FILE) -> Config:
    # 使用 YAML 兼容的 JSON 写法，保留脚本仅依赖标准库的约定。
    try:
        cfg = Config(**json.loads(path.read_text(encoding="utf-8")))
    except FileNotFoundError:
        raise BenchmarkError("请复制 config/config.yaml.tpl 到 config/config.yaml 并填写测试地址") from None
    except (TypeError, ValueError):
        raise BenchmarkError("config/config.yaml 格式或字段错误，请对照模板检查") from None
    if not all(isinstance(v, str) and v.strip() for v in vars(cfg).values()):
        raise BenchmarkError("配置项必须为非空字符串")
    if cfg.cpa_host.endswith(".invalid") or cfg.oss_bucket == "your-test-bucket":
        raise BenchmarkError("请先替换 config/config.yaml 中的示例地址和 Bucket")
    if not all(re.fullmatch(r"[A-Za-z0-9.-]+", h) for h in (cfg.cpa_host, cfg.oss_host)):
        raise BenchmarkError("主机名不能包含协议、端口或路径")
    if not cfg.cpa_path.startswith("/") or cfg.oss_endpoint_host.startswith("oss-accelerate"):
        raise BenchmarkError("请使用以 / 开头的 CPA 路径和非加速 OSS Endpoint")
    return cfg


def load_dotenv(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    namespace = None
    for raw in path.read_text(encoding="utf-8").splitlines():
        line = raw.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        key = key.strip().removeprefix("export ").strip()
        value = value.strip()
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
            value = value[1:-1]
        # 旧版 .env 可以使用自定义前缀，但不能拼接两套 OSS 配置。
        prefix, sep, field = key.partition("_OSS_")
        if sep and prefix:
            if namespace is not None and prefix != namespace:
                raise BenchmarkError("不能混用多个 OSS 配置前缀")
            namespace = prefix
            key = "CPA_OSS_" + field
        values[key] = value
    return values


def now_iso() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds")


def https_request(
    host: str,
    method: str,
    path_and_query: str,
    headers: dict[str, str],
    body: bytes | None,
    timeout: float,
) -> tuple[int, dict[str, str], bytes, dict[str, float], str | None]:
    """Return status, response headers, body and phase timings in milliseconds."""
    started = time.perf_counter()
    connection = http.client.HTTPSConnection(
        host, 443, timeout=timeout, context=ssl.create_default_context()
    )
    peer_ip = None
    try:
        connection.connect()
        connected = time.perf_counter()
        if connection.sock is not None:
            peer_ip = connection.sock.getpeername()[0]
        connection.request(method, path_and_query, body=body, headers=headers)
        request_sent = time.perf_counter()
        response = connection.getresponse()
        response_headers_at = time.perf_counter()
        response_headers = {key.lower(): value for key, value in response.getheaders()}
        first_chunk = response.read1(65536)
        first_body_chunk_at = time.perf_counter()
        remaining_body = response.read()
        finished = time.perf_counter()
        response_body = first_chunk + remaining_body
        timings = {
            "connect_ms": (connected - started) * 1000,
            "send_request_ms": (request_sent - connected) * 1000,
            "wait_response_headers_ms": (response_headers_at - request_sent) * 1000,
            "wait_first_body_chunk_ms": (first_body_chunk_at - response_headers_at)
            * 1000,
            "read_remaining_body_ms": (finished - first_body_chunk_at) * 1000,
            "read_body_ms": (finished - response_headers_at) * 1000,
            "total_ms": (finished - started) * 1000,
        }
        return response.status, response_headers, response_body, timings, peer_ip
    finally:
        connection.close()


def detect_image(data: bytes) -> tuple[str, str]:
    if data.startswith(IMAGE_TYPES["png"][1]):
        return "png", IMAGE_TYPES["png"][0]
    if data.startswith(IMAGE_TYPES["jpg"][1]):
        return "jpg", IMAGE_TYPES["jpg"][0]
    if len(data) >= 12 and data[:4] == b"RIFF" and data[8:12] == b"WEBP":
        return "webp", IMAGE_TYPES["webp"][0]
    raise BenchmarkError("unsupported or invalid image bytes")


def decode_data_url(value: str) -> tuple[bytes, str | None]:
    if not value.startswith("data:") or "," not in value:
        raise BenchmarkError("unsupported image URL; expected a Base64 data URL")
    metadata, encoded = value[5:].split(",", 1)
    parts = metadata.split(";")
    declared_mime = parts[0].lower() if parts and parts[0] else None
    if "base64" not in [part.lower() for part in parts[1:]]:
        raise BenchmarkError("data URL is not Base64 encoded")
    return decode_base64(encoded), declared_mime


def decode_base64(value: str) -> bytes:
    compact = re.sub(r"\s+", "", value)
    try:
        return base64.b64decode(compact, validate=True)
    except Exception as exc:
        raise BenchmarkError("invalid Base64 image data") from exc


def canonical_json_size(value: object) -> int:
    return len(
        json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    )


def response_field_sizes(payload: dict) -> dict:
    entries = payload.get("data")
    return {
        "top_level": {
            key: canonical_json_size(value) for key, value in payload.items()
        },
        "data_entries": [
            {
                key: canonical_json_size(value)
                for key, value in entry.items()
            }
            for entry in entries
            if isinstance(entry, dict)
        ]
        if isinstance(entries, list)
        else [],
    }


def parse_images(payload: dict) -> list[dict]:
    entries = payload.get("data")
    if not isinstance(entries, list) or not entries:
        raise BenchmarkError("response has no data[] images")

    images = []
    for index, entry in enumerate(entries):
        if not isinstance(entry, dict):
            raise BenchmarkError(f"data[{index}] is not an object")
        encoded = entry.get("b64_json")
        source = "b64_json"
        declared_mime = None
        if not isinstance(encoded, str) or not encoded:
            url = entry.get("url")
            if not isinstance(url, str):
                raise BenchmarkError(f"data[{index}] has neither b64_json nor a string url")
            encoded, declared_mime = decode_data_url(url)
            source = "url_data"
        else:
            encoded = decode_base64(encoded)
        data = encoded if isinstance(encoded, bytes) else decode_base64(encoded)
        image_format, content_type = detect_image(data)
        if declared_mime and declared_mime != content_type:
            raise BenchmarkError(
                f"data[{index}] MIME {declared_mime} does not match {content_type}"
            )
        url_value = entry.get("url")
        url_kind = None
        if isinstance(url_value, str):
            if url_value.startswith("data:"):
                url_kind = "data_base64"
            elif url_value.startswith("https://"):
                url_kind = "https"
            elif url_value.startswith("http://"):
                url_kind = "http"
            else:
                url_kind = "other"
        images.append(
            {
                "index": index,
                "source": source,
                "had_b64_json": isinstance(entry.get("b64_json"), str),
                "had_url": url_value is not None,
                "url_kind": url_kind,
                "format": image_format,
                "content_type": content_type,
                "declared_mime": declared_mime,
                "bytes": len(data),
                "sha256": hashlib.sha256(data).hexdigest(),
                "data": data,
            }
        )
    return images


def oss_signature(
    secret: str,
    method: str,
    content_md5: str,
    content_type: str,
    date_or_expires: str,
    resource: str,
) -> str:
    string_to_sign = "\n".join(
        [method, content_md5, content_type, date_or_expires, resource]
    )
    digest = hmac.new(
        secret.encode("utf-8"), string_to_sign.encode("utf-8"), hashlib.sha1
    ).digest()
    return base64.b64encode(digest).decode("ascii")


def object_key(oss_env: str, image_format: str, now: datetime) -> str:
    return (
        f"cpa-images/{oss_env}/{now.year:04d}/{now.month:02d}/{now.day:02d}/"
        f"{uuid.uuid4()}.{image_format}"
    )


def oss_error_summary(body: bytes) -> str:
    text = body.decode("utf-8", errors="replace")
    fields = []
    for tag in ("Code", "Message"):
        match = re.search(rf"<{tag}>(.*?)</{tag}>", text, re.DOTALL)
        if match:
            value = re.sub(r"<[^>]+>", "", match.group(1)).strip()
            fields.append(f"{tag.lower()}={value[:300]}")
    return " ".join(fields) if fields else "non-XML error response"


def upload_image(
    cfg: Config, image: dict, key: str, access_key_id: str, access_key_secret: str, timeout: float
) -> dict:
    data: bytes = image["data"]
    content_md5 = base64.b64encode(hashlib.md5(data).digest()).decode("ascii")
    date = formatdate(usegmt=True)
    resource = f"/{cfg.oss_bucket}/{key}"
    signature = oss_signature(
        access_key_secret,
        "PUT",
        content_md5,
        image["content_type"],
        date,
        resource,
    )
    path = quote(f"/{key}", safe="/")
    headers = {
        "Date": date,
        "Content-Type": image["content_type"],
        "Content-MD5": content_md5,
        "Authorization": f"OSS {access_key_id}:{signature}",
        "Content-Length": str(len(data)),
    }
    status, response_headers, body, timings, peer_ip = https_request(
        cfg.oss_host, "PUT", path, headers, data, timeout
    )
    if status not in (200, 201):
        request_id = response_headers.get("x-oss-request-id")
        raise BenchmarkError(
            f"OSS PUT returned HTTP {status} {oss_error_summary(body)} "
            f"request_id={request_id}"
        )
    etag = response_headers.get("etag", "").strip('"').lower()
    result = dict(timings)
    result.update(
        {
            "http_status": status,
            "peer_ip": peer_ip,
            "response_bytes": len(body),
            "etag_matches_md5": etag == hashlib.md5(data).hexdigest(),
            "oss_request_id": response_headers.get("x-oss-request-id"),
            "object_key": key,
            "endpoint": f"https://{cfg.oss_endpoint_host}",
            "accelerate": False,
        }
    )
    return result


def signed_download_path(cfg: Config, key: str, access_key_id: str, access_key_secret: str) -> str:
    expires = str(int(time.time()) + 600)
    resource = f"/{cfg.oss_bucket}/{key}"
    signature = oss_signature(
        access_key_secret, "GET", "", "", expires, resource
    )
    query = (
        f"OSSAccessKeyId={quote(access_key_id, safe='')}"
        f"&Expires={expires}"
        f"&Signature={quote(signature, safe='')}"
    )
    return f"{quote('/' + key, safe='/')}?{query}"


def verify_download(
    cfg: Config, image: dict, key: str, access_key_id: str, access_key_secret: str, timeout: float
) -> dict:
    path = signed_download_path(cfg, key, access_key_id, access_key_secret)
    status, response_headers, body, timings, peer_ip = https_request(
        cfg.oss_host, "GET", path, {}, None, timeout
    )
    if status != 200:
        request_id = response_headers.get("x-oss-request-id")
        raise BenchmarkError(
            f"OSS signed GET returned HTTP {status} {oss_error_summary(body)} "
            f"request_id={request_id}"
        )
    result = dict(timings)
    result.update(
        {
            "http_status": status,
            "peer_ip": peer_ip,
            "response_bytes": len(body),
            "sha256_matches": hashlib.sha256(body).hexdigest() == image["sha256"],
            "length_matches": len(body) == image["bytes"],
            "oss_request_id": response_headers.get("x-oss-request-id"),
        }
    )
    if not result["sha256_matches"] or not result["length_matches"]:
        raise BenchmarkError("downloaded object differs from decoded source image")
    return result


def redact_text(text: str) -> str:
    text = re.sub(r"(?i)(signature=)[^&\s\"']+", r"\1<redacted>", text)
    text = re.sub(r"(?i)(ossaccesskeyid=)[^&\s\"']+", r"\1<redacted>", text)
    text = re.sub(
        r"(?i)(authorization\s*[:=]\s*bearer\s+)[^\s,\"']+",
        r"\1<redacted>",
        text,
    )
    return text


def error_details(body: bytes, prompt: str) -> str:
    text = body.decode("utf-8", errors="replace")[:1600]
    text = text.replace(prompt, "<redacted-prompt>")
    text = re.sub(r"data:image/[^;\s]+;base64,[A-Za-z0-9+/=\s]+", "<redacted-image>", text)
    return redact_text(text)


def write_run(result: dict) -> Path:
    RUN_DIR.mkdir(parents=True, exist_ok=True)
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    path = RUN_DIR / f"{stamp}-{result['model']}.json"
    path.write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    os.chmod(path, 0o600)
    return path


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--env-file", type=Path, default=DEFAULT_ENV_FILE)
    parser.add_argument("--model", default="gpt-image-2")
    parser.add_argument("--size", default="1024x1024")
    parser.add_argument("--response-format", choices=("omit", "b64_json"), default="omit")
    parser.add_argument("--timeout", type=float, default=600)
    parser.add_argument("--oss-env", choices=("test",), required=True)
    parser.add_argument("--skip-download-check", action="store_true")
    args = parser.parse_args()

    cfg = load_config()
    env = load_dotenv(args.env_file)
    if env.get("CPA_OSS_ENV", "test") != "test" or env.get("CPA_OSS_BUCKET", cfg.oss_bucket) != cfg.oss_bucket:
        raise BenchmarkError("仅允许 test 环境且 Bucket 必须与 config/config.yaml 一致")
    cpa_key = env.get("CPA-API-KEY") or env.get("CPA_API_KEY")
    oss_key_id = env.get("CPA_OSS_ACCESSKEY_ID") or env.get("OSS_ACCESS_KEY_ID")
    oss_key_secret = env.get("CPA_OSS_ACCESSKEY_SECRET") or env.get(
        "OSS_ACCESS_KEY_SECRET"
    )
    if not cpa_key:
        raise BenchmarkError("CPA API key missing from env file")
    if not oss_key_id or not oss_key_secret:
        raise BenchmarkError("OSS credentials missing from env file")

    request_payload = {
        "model": args.model,
        "prompt": PROMPT,
        "n": 1,
        "size": args.size,
    }
    if args.response_format != "omit":
        request_payload["response_format"] = args.response_format
    request_body = json.dumps(request_payload, ensure_ascii=False).encode("utf-8")
    result = {
        "schema_version": 1,
        "status": "started",
        "started_at": now_iso(),
        "model": args.model,
        "request": {
            "endpoint": f"https://{cfg.cpa_host}{cfg.cpa_path}",
            "network": "direct; http.client does not use proxy environment or system proxies",
            "proxy_env_vars_present": sorted(
                name
                for name in (
                    "HTTP_PROXY",
                    "HTTPS_PROXY",
                    "ALL_PROXY",
                    "http_proxy",
                    "https_proxy",
                    "all_proxy",
                )
                if os.environ.get(name)
            ),
            "n": 1,
            "size": args.size,
            "response_format": args.response_format,
            "prompt_profile": PROMPT_PROFILE,
        },
        "oss": {
            "bucket": cfg.oss_bucket,
            "env": args.oss_env,
            "endpoint": f"https://{cfg.oss_endpoint_host}",
            "accelerate": False,
            "signed_download_expires_seconds": 600,
        },
        "images": [],
    }

    total_started = time.perf_counter()
    try:
        status, response_headers, response_body, timings, peer_ip = https_request(
            cfg.cpa_host,
            "POST",
            cfg.cpa_path,
            {
                "Authorization": f"Bearer {cpa_key}",
                "Content-Type": "application/json",
                "Accept": "application/json",
                "Content-Length": str(len(request_body)),
            },
            request_body,
            args.timeout,
        )
        result["cpa"] = {
            "http_status": status,
            "peer_ip": peer_ip,
            "response_bytes": len(response_body),
            "content_length_header": response_headers.get("content-length"),
            "transfer_encoding": response_headers.get("transfer-encoding"),
            "request_id": response_headers.get("x-request-id")
            or response_headers.get("request-id"),
            "timings_ms": timings,
        }
        if status != 200:
            print(f"CPA returned HTTP {status}", file=sys.stderr)
            print(error_details(response_body, PROMPT), file=sys.stderr)
            raise BenchmarkError(f"CPA HTTP {status}")

        decode_started = time.perf_counter()
        try:
            payload = json.loads(response_body)
        except json.JSONDecodeError as exc:
            raise BenchmarkError("CPA response is not valid JSON") from exc
        result["cpa"]["canonical_response_field_bytes"] = response_field_sizes(payload)
        images = parse_images(payload)
        local_ready = time.perf_counter()
        result["cpa"].update(
            {
                "response_model": payload.get("model"),
                "created": payload.get("created"),
                "usage": payload.get("usage"),
                "image_count": len(images),
            }
        )
        result["decode"] = {
            "json_parse_base64_validation_and_format_ms": (local_ready - decode_started)
            * 1000,
            "time_to_local_images_ms": (local_ready - total_started) * 1000,
        }

        upload_started = time.perf_counter()
        for image in images:
            key = object_key(args.oss_env, image["format"], datetime.now(BEIJING_TZ))
            upload = upload_image(
                cfg, image, key, oss_key_id, oss_key_secret, args.timeout
            )
            result["images"].append(
                {
                    "index": image["index"],
                    "source": image["source"],
                    "had_b64_json": image["had_b64_json"],
                    "had_url": image["had_url"],
                    "url_kind": image["url_kind"],
                    "format": image["format"],
                    "declared_mime": image["declared_mime"],
                    "bytes": image["bytes"],
                    "sha256": image["sha256"],
                    "upload": upload,
                }
            )
        upload_finished = time.perf_counter()
        result["upload_wall_ms"] = (upload_finished - upload_started) * 1000
        result["end_to_end_until_uploaded_ms"] = (
            upload_finished - total_started
        ) * 1000

        if not args.skip_download_check:
            for image, image_result in zip(images, result["images"], strict=True):
                image_result["download_verify"] = verify_download(
                    cfg, image,
                    image_result["upload"]["object_key"],
                    oss_key_id,
                    oss_key_secret,
                    args.timeout,
                )
        result["status"] = "success"
    except Exception as exc:
        result["status"] = "failed"
        result["error_category"] = type(exc).__name__
        run_path = write_run(result)
        print(
            f"benchmark failed: {type(exc).__name__}: {redact_text(str(exc))}",
            file=sys.stderr,
        )
        print(f"partial run metadata: {run_path}", file=sys.stderr)
        return 1

    result["finished_at"] = now_iso()
    run_path = write_run(result)

    cpa = result["cpa"]
    print(f"model={args.model} images={len(result['images'])}")
    print(
        f"cpa_http={cpa['http_status']} "
        f"cpa_total={cpa['timings_ms']['total_ms'] / 1000:.3f}s "
        f"headers={cpa['timings_ms']['wait_response_headers_ms'] / 1000:.3f}s "
        f"body={cpa['timings_ms']['read_body_ms'] / 1000:.3f}s "
        f"response_bytes={cpa['response_bytes']}"
    )
    print(
        f"local_ready={result['decode']['time_to_local_images_ms'] / 1000:.3f}s "
        f"decode_and_validate={result['decode']['json_parse_base64_validation_and_format_ms'] / 1000:.3f}s"
    )
    for image in result["images"]:
        upload = image["upload"]
        mib_s = image["bytes"] / 1024 / 1024 / (upload["total_ms"] / 1000)
        print(
            f"image[{image['index']}] format={image['format']} "
            f"bytes={image['bytes']} "
            f"oss_put={upload['total_ms'] / 1000:.3f}s "
            f"connect={upload['connect_ms'] / 1000:.3f}s "
            f"wait_headers={upload['wait_response_headers_ms'] / 1000:.3f}s "
            f"throughput={mib_s:.3f}MiB/s "
            f"etag_md5={upload['etag_matches_md5']}"
        )
        if "download_verify" in image:
            download = image["download_verify"]
            print(
                f"download_verify total={download['total_ms'] / 1000:.3f}s "
                f"sha256={download['sha256_matches']}"
            )
    print(
        f"end_to_end_until_uploaded={result['end_to_end_until_uploaded_ms'] / 1000:.3f}s "
        f"run_metadata={run_path}"
    )
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except BenchmarkError as exc:
        print(f"benchmark error: {exc}", file=sys.stderr)
        raise SystemExit(1)
