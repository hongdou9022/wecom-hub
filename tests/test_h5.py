from app.config import Config
from app.h5 import _session_secret, make_token, verify_token


def test_token_roundtrip():
    secret = "unit-test-secret"
    token = make_token(secret, "ZhangJian", "张健")
    data = verify_token(secret, token)
    assert data is not None
    assert data["uid"] == "ZhangJian"
    assert data["name"] == "张健"


def test_token_bad_signature():
    token = make_token("secret-a", "ZhangJian", "张健")
    assert verify_token("secret-b", token) is None
    assert verify_token("secret-b", token + "x") is None
    assert verify_token("secret-b", "garbage") is None
    assert verify_token("secret-b", None) is None


def test_session_secret_derived_when_missing():
    cfg = Config(api_key="k", h5_access_code="code")
    s1 = _session_secret(cfg)
    s2 = _session_secret(cfg)
    assert s1 == s2 and len(s1) == 64
    assert _session_secret(Config(api_key="k", h5_access_code="code", h5_session_secret="fixed")) == "fixed"