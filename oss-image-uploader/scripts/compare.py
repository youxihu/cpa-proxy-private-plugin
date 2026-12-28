"""本机直连对比基线与 CPA 插件，按请求至 URL 可用计时，另计回读。"""
import argparse
import json
import os
import time
from datetime import datetime
from urllib.parse import parse_qs, unquote, urlsplit

import baseline as base


def run(cfg, env, mode, timeout):
    payload = dict(model="gpt-image-2", prompt=base.PROMPT, n=1, size="1024x1024")
    if mode == "B":
        payload["upload_to_oss"] = True
    headers = {"Authorization": "Bearer " + (env.get("CPA-API-KEY") or env["CPA_API_KEY"]),
               "Content-Type": "application/json", "Accept": "application/json"}
    body = json.dumps(payload, ensure_ascii=False).encode()
    result = {"mode": mode, "started": base.now_iso(), "status": "failed"}
    try:
        start = time.perf_counter()
        code, _, raw, timings, peer = base.https_request(
            cfg.cpa_host, "POST", cfg.cpa_path, headers, body, timeout)
        result.update(http=code, peer=peer, response_bytes=len(raw),
                      cpa_ms=timings["total_ms"], headers_ms=timings["wait_response_headers_ms"],
                      body_ms=timings["read_body_ms"])
        if code != 200:
            return result
        data = json.loads(raw)
        [entry] = data["data"]
        host = cfg.oss_host
        if mode == "A":
            [image] = base.parse_images(data)
            key = base.object_key("test", image["format"], datetime.now(base.BEIJING_TZ))
            creds = env["CPA_OSS_ACCESSKEY_ID"], env["CPA_OSS_ACCESSKEY_SECRET"]
            put = base.upload_image(cfg, image, key, *creds, timeout)
            result.update(put_ms=put["total_ms"], put_peer=put["peer_ip"])
            # 基线签发 URL 后立即记录结束时间，回读不计入业务耗时。
            path = base.signed_download_path(cfg, key, *creds)
        else:
            if (not isinstance(entry.get("url"), str)
                    or "b64_json" in entry or "encrypted_edit_state" in entry):
                result["status"] = "unexpected_response"
                return result
            result.update(response_fields=sorted(data), image_fields=sorted(entry))
            u = urlsplit(entry["url"])
            result["encoded_slash"] = "%2f" in u.path.lower()
            public_host = env.get("CPA_OSS_PUBLIC_HOST")
            host = public_host or cfg.oss_host
            if (u.scheme != "https" or u.netloc != host or u.fragment
                    or not unquote(u.path).startswith("/cpa-images/test/")
                    or (public_host and (u.query or "%" in u.path))
                    or (not public_host and not parse_qs(u.query).get("x-oss-signature"))):
                result["status"] = "invalid_url"
                return result
            key = unquote(u.path)[1:]
            path = u.path + ("?" + u.query if u.query else "")
        result.update(total_ms=(time.perf_counter() - start) * 1000, key=key)
        status, _, img, dt, ip = base.https_request(host, "GET", path, {}, None, timeout)
        result.update(get_http=status, get_ms=dt["total_ms"], get_peer=ip, image_bytes=len(img))
        if status == 200 and base.detect_image(img) and (mode == "B" or img == image["data"]):
            result["status"] = "ok"
    except Exception as exc:
        result["error"] = type(exc).__name__
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("sequence", help="按顺序执行，例如 BA 或 ABAB")
    parser.add_argument("--timeout", type=int, default=300)
    args = parser.parse_args()
    if not args.sequence or set(args.sequence) - set("AB"):
        parser.error("只接受 A 和 B")
    os.umask(0o077)
    try:
        cfg = base.load_config()
    except base.BenchmarkError as exc:
        parser.error(str(exc))
    env = base.load_dotenv(base.DEFAULT_ENV_FILE)
    if env.get("CPA_OSS_ENV") != "test" or env.get("CPA_OSS_BUCKET") != cfg.oss_bucket:
        parser.error("仅允许 test 环境且 Bucket 必须与 config/config.yaml 一致")
    base.RUN_DIR.mkdir(exist_ok=True)
    output = base.RUN_DIR / ("compare-" + time.strftime("%Y%m%d-%H%M%S") + ".jsonl")
    with output.open("x") as f:
        for mode in args.sequence:
            row = run(cfg, env, mode, args.timeout)
            line = json.dumps(row)
            print(line, file=f, flush=True)
            print(line, flush=True)
            if row["status"] != "ok":
                raise SystemExit(1)
