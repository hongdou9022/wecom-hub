"""H5 家庭面板：静态页面 + 独立账号登录 + 免企业微信的操作接口。"""

from __future__ import annotations

import base64
import hashlib
import hmac
import json
import logging
import time
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any

from aiohttp import web

from .config import Config
from .pins import gen_pin, hash_pin, verify_pin
from .service import REPEAT_LABELS, REPEAT_VALUES, Hub, next_due

log = logging.getLogger("wecom_hub.h5")

COOKIE_NAME = "wecom_hub_session"
COOKIE_DAYS = 30
STATIC_DIR = Path(__file__).parent / "static"

# 简单的内存防爆破：同一账号连续失败 5 次锁定 15 分钟
_MAX_FAILS = 5
_LOCK_SECONDS = 15 * 60
_fails: dict[str, list[float]] = {}


# ---------- 会话 token（HMAC-SHA256 签名，无需服务端存储） ----------


def _session_secret(cfg: Config) -> str:
    if cfg.h5_session_secret:
        return cfg.h5_session_secret
    return hashlib.sha256(f"{cfg.api_key}|wecom-hub-h5".encode("utf-8")).hexdigest()


def make_token(secret: str, uid: str, name: str, days: int = COOKIE_DAYS) -> str:
    payload = {"uid": uid, "name": name, "exp": int(time.time() + days * 86400)}
    raw = (
        base64.urlsafe_b64encode(
            json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        )
        .decode("ascii")
        .rstrip("=")
    )
    sig = hmac.new(secret.encode("utf-8"), raw.encode("ascii"), hashlib.sha256).hexdigest()
    return f"{raw}.{sig}"


def verify_token(secret: str, token: str | None) -> dict[str, Any] | None:
    if not token or "." not in token:
        return None
    try:
        raw, sig = token.split(".", 1)
        good = hmac.new(secret.encode("utf-8"), raw.encode("ascii"), hashlib.sha256).hexdigest()
        if not hmac.compare_digest(sig, good):
            return None
        pad = "=" * (-len(raw) % 4)
        data = json.loads(base64.urlsafe_b64decode(raw + pad).decode("utf-8"))
        if int(data.get("exp", 0)) < time.time():
            return None
        if not data.get("uid"):
            return None
        return data
    except Exception:  # noqa: BLE001
        return None


# ---------- 路由 ----------


def register_h5_routes(application: web.Application, cfg: Config, hub: Hub) -> None:
    secret = _session_secret(cfg)

    def _err(message: str, status: int = 400) -> web.Response:
        return web.json_response({"ok": False, "error": message}, status=status)

    async def _synced_users() -> list[dict[str, Any]]:
        users = await hub.app.list_users()
        hub.store.sync_h5_users(users, cfg.admin_userids)
        return users

    def _session(request: web.Request) -> dict[str, Any] | None:
        return verify_token(secret, request.cookies.get(COOKIE_NAME))

    async def _auth(request: web.Request) -> tuple[dict[str, Any] | None, web.Response | None]:
        session = _session(request)
        if not session:
            return None, _err("请先登录", 401)
        user = hub.store.get_h5_user(str(session["uid"]))
        if not user:
            return None, _err("账号不存在，请重新登录", 401)
        return user, None

    def _user_payload(user: dict[str, Any]) -> dict[str, Any]:
        return {
            "userid": user["userid"],
            "name": user["name"] or user["userid"],
            "is_admin": bool(user.get("is_admin")),
        }

    async def index(_: web.Request) -> web.StreamResponse:
        page = STATIC_DIR / "index.html"
        if not page.exists():
            return web.Response(text="H5 page missing", status=404)
        resp = web.FileResponse(page)
        resp.headers["Cache-Control"] = "no-cache"
        return resp

    async def favicon(_: web.Request) -> web.Response:
        return web.Response(status=204)

    async def members(_: web.Request) -> web.Response:
        """登录页下拉用：仅返回姓名和 userid。"""
        await _synced_users()
        rows = hub.store.list_h5_users()
        return web.json_response(
            {"ok": True, "members": [{"userid": r["userid"], "name": r["name"]} for r in rows]}
        )

    async def login(request: web.Request) -> web.Response:
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        userid = str(data.get("userid", "")).strip()
        pin = str(data.get("pin", "")).strip()
        if not userid or not pin:
            return _err("请选择成员并输入登录码")
        if len(pin) > 32:
            return _err("登录码不正确", 401)

        state = _fails.get(userid)
        now = time.time()
        if state and state[1] > now:
            mins = int((state[1] - now) // 60) + 1
            return _err(f"登录码错误次数过多，请 {mins} 分钟后再试", 429)

        await _synced_users()
        user = hub.store.get_h5_user(userid)
        if not user:
            return _err("成员不存在，请刷新页面重试", 401)
        if not verify_pin(pin, user.get("pin_hash"), user.get("pin_salt")):
            state = state or [0.0, 0.0]
            state[0] += 1
            if state[0] >= _MAX_FAILS:
                state[0] = 0
                state[1] = now + _LOCK_SECONDS
            _fails[userid] = state
            log.warning("H5 登录失败：%s（连续 %d 次）", userid, int(state[0] or _MAX_FAILS))
            return _err("登录码不正确", 401)

        _fails.pop(userid, None)
        token = make_token(secret, userid, user["name"] or userid)
        resp = web.json_response({"ok": True, "user": _user_payload(user)})
        proto = request.headers.get("X-Forwarded-Proto", request.scheme).split(",")[0].strip()
        resp.set_cookie(
            COOKIE_NAME,
            token,
            max_age=COOKIE_DAYS * 86400,
            httponly=True,
            samesite="Lax",
            secure=(proto == "https"),
            path="/",
        )
        return resp

    async def logout(_: web.Request) -> web.Response:
        resp = web.json_response({"ok": True})
        resp.del_cookie(COOKIE_NAME, path="/")
        return resp

    async def session_info(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        return web.json_response({"ok": True, "user": _user_payload(user)})

    def _reminder_payload(r: dict[str, Any], name_map: dict[str, str]) -> dict[str, Any]:
        return {
            "id": int(r["id"]),
            "due_at": int(r["due_at"]),
            "due_text": hub._fmt_local(int(r["due_at"])),
            "target_userid": r["target_userid"],
            "target_name": r["target_name"],
            "content": r["content"],
            "repeat": r["repeat"] or "",
            "repeat_label": REPEAT_LABELS.get(r["repeat"] or "", ""),
            "creator": r["creator"],
            "creator_name": name_map.get(r["creator"], r["creator"]),
            "status": r["status"],
        }

    async def list_reminders(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        show_all = request.query.get("all") == "1" and bool(user.get("is_admin"))
        rows = hub.store.list_pending(None if show_all else user["userid"], limit=80)
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        return web.json_response(
            {"ok": True, "scope": "all" if show_all else "mine",
             "reminders": [_reminder_payload(r, name_map) for r in rows]}
        )

    async def history(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        show_all = request.query.get("all") == "1" and bool(user.get("is_admin"))
        rows = hub.store.list_recent(None if show_all else user["userid"], limit=30)
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        return web.json_response(
            {"ok": True, "history": [_reminder_payload(r, name_map) for r in rows]}
        )

    async def create_reminder(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        content = str(data.get("content", "")).strip()
        target_userid = str(data.get("target_userid", "")).strip() or user["userid"]
        due_raw = str(data.get("due", "")).strip()
        repeat = str(data.get("repeat", "")).strip()
        if repeat in ("", "none"):
            repeat = ""
        if repeat and repeat not in REPEAT_VALUES:
            return _err("重复规则不支持")
        repeat = repeat or None
        if not content:
            return _err("请填写提醒内容")
        if len(content) > 500:
            return _err("提醒内容太长（最多 500 字）")

        users = await _synced_users()
        if target_userid == "@all":
            target_name = "全员"
        else:
            target = next((u for u in users if u["userid"] == target_userid), None)
            if not target:
                return _err("提醒对象不存在，请刷新页面重试")
            target_name = target["name"]

        try:
            due_dt = datetime.strptime(due_raw.replace("T", " ")[:16], "%Y-%m-%d %H:%M")
        except ValueError:
            return _err("时间格式不正确，应为 2026-12-25 09:00")
        due_dt = due_dt.replace(tzinfo=hub.tz)
        now = hub.now()
        if repeat:
            while due_dt <= now:
                due_dt = next_due(due_dt, repeat)
        elif due_dt <= now:
            return _err("时间已经过去了，请选择未来的时间")

        rid = hub.store.add_reminder(
            creator=user["userid"],
            target_userid=target_userid,
            target_name=target_name,
            content=content,
            due_at=int(due_dt.timestamp()),
            repeat=repeat,
            chattype="h5",
            chatid="",
        )
        log.info("H5 新提醒 #%s：%s → %s @ %s (%s)", rid, user["userid"], target_name, due_dt, repeat or "once")
        return web.json_response(
            {"ok": True, "id": rid, "due_text": due_dt.strftime("%Y-%m-%d %H:%M")}
        )

    async def cancel_reminder(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            rid = int(request.match_info["rid"])
        except ValueError:
            return _err("提醒编号不正确")
        ok = hub.store.cancel_reminder(
            rid, actor=user["userid"], is_admin=bool(user.get("is_admin"))
        )
        if not ok:
            return _err("没找到可取消的提醒（只能取消自己创建的）", 404)
        log.info("H5 取消提醒 #%s by %s", rid, user["userid"])
        return web.json_response({"ok": True})

    async def broadcast(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        content = str(data.get("content", "")).strip()
        if not content:
            return _err("请填写通报内容")
        if len(content) > 1000:
            return _err("通报内容太长（最多 1000 字）")
        try:
            await hub.broadcast(user["userid"], content)
        except PermissionError as exc:
            return _err(str(exc), 403)
        except Exception as exc:  # noqa: BLE001
            log.exception("H5 全员通报失败")
            return _err(f"发送失败：{exc}", 502)
        log.info("H5 全员通报 by %s：%s", user["userid"], content[:60])
        return web.json_response({"ok": True})

    # ---------- 修改自己的登录码 ----------

    async def change_own_pin(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        old_pin = str(data.get("old_pin", "")).strip()
        new_pin = str(data.get("new_pin", "")).strip()
        if not old_pin or not new_pin:
            return _err("请填写原登录码和新登录码")
        if not (4 <= len(new_pin) <= 8 and new_pin.isdigit()):
            return _err("新登录码需为 4–8 位数字")
        if old_pin == new_pin:
            return _err("新登录码不能和原登录码相同")
        fresh = hub.store.get_h5_user(user["userid"])
        if not fresh or not verify_pin(old_pin, fresh.get("pin_hash"), fresh.get("pin_salt")):
            return _err("原登录码不正确", 401)
        pin_hash, pin_salt = hash_pin(new_pin)
        hub.store.set_h5_pin(user["userid"], pin_hash, pin_salt)
        _fails.pop(user["userid"], None)
        log.info("成员 %s 修改了自己的 H5 登录码", user["userid"])
        return web.json_response({"ok": True})

    # ---------- 管理员接口 ----------

    async def admin_users(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        if not user.get("is_admin"):
            return _err("需要管理员权限", 403)
        await _synced_users()
        rows = hub.store.list_h5_users()
        return web.json_response(
            {
                "ok": True,
                "users": [
                    {
                        "userid": r["userid"],
                        "name": r["name"],
                        "has_pin": bool(r["has_pin"]),
                        "is_admin": bool(r["is_admin"]),
                    }
                    for r in rows
                ],
            }
        )

    async def admin_reset_pin(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        if not user.get("is_admin"):
            return _err("需要管理员权限", 403)
        target_uid = str(request.match_info["userid"])
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            data = {}
        await _synced_users()
        target = hub.store.get_h5_user(target_uid)
        if not target:
            return _err("成员不存在", 404)
        pin = str(data.get("pin", "")).strip()
        if pin:
            if not (4 <= len(pin) <= 8 and pin.isdigit()):
                return _err("登录码需为 4–8 位数字")
        else:
            pin = gen_pin(6)
        pin_hash, pin_salt = hash_pin(pin)
        hub.store.set_h5_pin(target_uid, pin_hash, pin_salt)
        _fails.pop(target_uid, None)
        log.info("管理员 %s 重置了 %s 的 H5 登录码", user["userid"], target_uid)
        return web.json_response(
            {"ok": True, "userid": target_uid, "name": target["name"], "pin": pin}
        )

    application.router.add_get("/", index)
    application.router.add_get("/favicon.ico", favicon)
    application.router.add_get("/h5/api/members", members)
    application.router.add_post("/h5/api/login", login)
    application.router.add_post("/h5/api/logout", logout)
    application.router.add_get("/h5/api/session", session_info)
    application.router.add_get("/h5/api/reminders", list_reminders)
    application.router.add_post("/h5/api/reminders", create_reminder)
    application.router.add_delete("/h5/api/reminders/{rid}", cancel_reminder)
    application.router.add_get("/h5/api/history", history)
    application.router.add_post("/h5/api/broadcast", broadcast)
    application.router.add_post("/h5/api/me/pin", change_own_pin)
    application.router.add_get("/h5/api/admin/users", admin_users)
    application.router.add_post("/h5/api/admin/users/{userid}/pin", admin_reset_pin)