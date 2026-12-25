"""从本机插件 .env 计算 CPA 的调用方标识。"""
import hashlib

from baseline import DEFAULT_ENV_FILE, load_dotenv


def caller_scope() -> str:
    key = load_dotenv(DEFAULT_ENV_FILE).get("CPA-API-KEY", "").strip()
    if not key:
        raise SystemExit("missing CPA-API-KEY")
    return hashlib.sha256(b"cli-proxy-api:caller-scope:v1\x00" + key.encode()).hexdigest()


if __name__ == "__main__":
    print(caller_scope())
