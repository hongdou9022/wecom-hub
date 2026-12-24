from app.config import Config
from app.h5 import _session_secret, make_token, verify_token
from app.pins import gen_pin, hash_pin, verify_pin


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
    cfg = Config(api_key="k")
    s1 = _session_secret(cfg)
    s2 = _session_secret(cfg)
    assert s1 == s2 and len(s1) == 64
    assert _session_secret(Config(api_key="k", h5_session_secret="fixed")) == "fixed"


def test_pin_hash_and_verify():
    pin = "123456"
    digest, salt = hash_pin(pin)
    assert digest != pin and len(salt) == 32
    assert verify_pin(pin, digest, salt) is True
    assert verify_pin("123457", digest, salt) is False
    assert verify_pin(pin, None, salt) is False
    assert verify_pin(pin, digest, None) is False
    # 同一 PIN 每次加盐哈希不同
    digest2, salt2 = hash_pin(pin)
    assert digest2 != digest and salt2 != salt


def test_gen_pin_is_six_digits():
    for _ in range(20):
        pin = gen_pin()
        assert len(pin) == 6 and pin.isdigit()


def test_h5_pin_login_flow(tmp_path):
    """端到端：管理员初始码登录 → 重置成员码 → 成员独立登录 → 按人隔离提醒与历史。"""
    import asyncio
    from datetime import datetime, timedelta
    from zoneinfo import ZoneInfo

    from aiohttp import web
    from aiohttp.test_utils import TestClient, TestServer

    from app.h5 import register_h5_routes
    from app.service import Hub
    from app.store import Store

    class FakeApp:
        ready = True

        def __init__(self):
            self.sent = []

        async def get_token(self):
            return "tok"

        async def list_users(self, force_refresh=False):
            return [{"userid": "a", "name": "甲"}, {"userid": "b", "name": "乙"}]

        async def send_text(self, userid, content):
            self.sent.append((userid, content))
            return ["m1"]

    class FakeWs:
        is_connected = True

        def __init__(self):
            self.sent = []

        async def send_message(self, userid, payload):
            self.sent.append((userid, payload))

    async def run():
        cfg = Config(
            api_key="k",
            admin_userids=("a",),
            h5_admin_pin="654321",
            db_path=str(tmp_path / "h5.db"),
        )
        store = Store(cfg.db_path)
        fake_app = FakeApp()
        hub = Hub(cfg, store, fake_app, FakeWs())
        await hub.on_authenticated()

        application = web.Application()
        register_h5_routes(application, cfg, hub)
        async with TestClient(TestServer(application)) as client:
            def use(token):
                client.session.cookie_jar.clear()
                client.session.cookie_jar.update_cookies(
                    {"wecom_hub_session": token}, response_url=client.make_url("/")
                )

            # 成员列表可见
            r = await client.get("/h5/api/members")
            data = await r.json()
            assert {m["userid"] for m in data["members"]} == {"a", "b"}

            # 未登录被拒
            r = await client.get("/h5/api/reminders")
            assert r.status == 401

            # 管理员用 H5_ADMIN_PIN 登录
            r = await client.post("/h5/api/login", json={"userid": "a", "pin": "654321"})
            assert r.status == 200
            data = await r.json()
            assert data["user"]["is_admin"] is True
            admin_token = r.cookies["wecom_hub_session"].value

            # 错误 PIN
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": "000000"})
            assert r.status == 401
            use(admin_token)

            # 管理员给 b 重置登录码（随机）
            r = await client.post("/h5/api/admin/users/b/pin", json={})
            assert r.status == 200
            b_pin = (await r.json())["pin"]
            assert len(b_pin) == 6 and b_pin.isdigit()

            # 管理员自定义登录码：非法格式拒绝
            r = await client.post("/h5/api/admin/users/b/pin", json={"pin": "12ab"})
            assert r.status == 400
            r = await client.post("/h5/api/admin/users/b/pin", json={"pin": "246810"})
            assert r.status == 200
            assert (await r.json())["pin"] == "246810"

            # 普通成员不能访问管理员接口
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": b_pin})
            assert r.status == 401
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": "246810"})
            assert r.status == 200
            b_token = r.cookies["wecom_hub_session"].value
            use(b_token)
            r = await client.get("/h5/api/admin/users")
            assert r.status == 403

            # 成员自己改登录码：未登录拒绝、原码错拒绝、格式错拒绝、成功
            client.session.cookie_jar.clear()
            r = await client.post("/h5/api/me/pin", json={"old_pin": "246810", "new_pin": "8899"})
            assert r.status == 401
            use(b_token)
            r = await client.post("/h5/api/me/pin", json={"old_pin": "246810", "new_pin": "8899"})
            assert r.status == 200
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": "246810"})
            assert r.status == 401
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": "8899"})
            assert r.status == 200
            b_token = r.cookies["wecom_hub_session"].value
            use(b_token)
            r = await client.post("/h5/api/me/pin", json={"old_pin": "000000", "new_pin": "5566"})
            assert r.status == 401
            r = await client.post("/h5/api/me/pin", json={"old_pin": "8899", "new_pin": "12"})
            assert r.status == 400
            r = await client.post("/h5/api/me/pin", json={"old_pin": "8899", "new_pin": "8899"})
            assert r.status == 400
            r = await client.post("/h5/api/me/pin", json={"old_pin": "8899", "new_pin": "5566"})
            assert r.status == 200
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": "5566"})
            assert r.status == 200
            b_token = r.cookies["wecom_hub_session"].value
            use(b_token)
            r = await client.post("/h5/api/logout", json={})
            assert r.status == 200
            r = await client.get("/h5/api/reminders")
            assert r.status == 401
            use(b_token)

            # b 创建提醒（提醒全员）；a 默认看不到 b 的待提醒，勾选全部才可见
            tz = ZoneInfo("Asia/Shanghai")
            due = (datetime.now(tz) + timedelta(hours=2)).strftime("%Y-%m-%dT%H:%M")
            r = await client.post(
                "/h5/api/reminders",
                json={"target_userid": "@all", "due": due, "content": "倒垃圾", "repeat": "daily"},
            )
            assert r.status == 200
            rid = (await r.json())["id"]

            use(admin_token)
            r = await client.get("/h5/api/reminders")
            assert (await r.json())["reminders"] == []
            r = await client.get("/h5/api/reminders?all=1")
            rows = (await r.json())["reminders"]
            assert len(rows) == 1 and rows[0]["creator_name"] == "乙" and rows[0]["repeat_label"] == "每天"
            r = await client.get("/h5/api/reminders")
            assert (await r.json())["reminders"] == []

            use(b_token)
            r = await client.get("/h5/api/reminders?all=1")
            data = await r.json()
            assert data["scope"] == "mine" and len(data["reminders"]) == 1

            # 取消：a 作为管理员可取消 b 的提醒
            use(admin_token)
            r = await client.delete(f"/h5/api/reminders/{rid}")
            assert r.status == 200
            r = await client.get("/h5/api/history?all=1")
            hist = (await r.json())["history"]
            assert hist and hist[0]["status"] == "cancelled"
            use(b_token)
            r = await client.get("/h5/api/history")
            assert (await r.json())["history"][0]["id"] == rid

            # 全员通报带发送人
            r = await client.post("/h5/api/broadcast", json={"content": "明早停水"})
            assert r.status == 200
            assert fake_app.sent[-1][0] == "@all" and "乙" in fake_app.sent[-1][1]

        store.close()

    asyncio.run(run())