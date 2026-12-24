"""H5 登录码（PIN）生成与哈希校验。"""

from __future__ import annotations

import hashlib
import hmac
import secrets

_PBKDF2_ROUNDS = 120_000


def gen_pin(digits: int = 6) -> str:
    return f"{secrets.randbelow(10 ** digits):0{digits}d}"


def hash_pin(pin: str, salt: str | None = None) -> tuple[str, str]:
    salt = salt or secrets.token_hex(16)
    digest = hashlib.pbkdf2_hmac(
        "sha256", pin.encode("utf-8"), bytes.fromhex(salt), _PBKDF2_ROUNDS
    ).hex()
    return digest, salt


def verify_pin(pin: str, pin_hash: str | None, salt: str | None) -> bool:
    if not pin_hash or not salt:
        return False
    try:
        digest, _ = hash_pin(pin, salt)
    except ValueError:
        return False
    return hmac.compare_digest(digest, pin_hash)