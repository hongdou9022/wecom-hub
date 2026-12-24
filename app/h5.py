"""H5 家庭面板：静态页面 + 免企业微信的操作接口（Cookie 会话）。"""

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
from .service import Hub

log = logging.getLogger("wecom_hub.h5")

COOKIE_NAME = "wecom_hub_session"
COOKIE_DAYS = 30
STATIC_DIR = Path(__file__).parent / "static"


# ---------- 会话 token（HMAC-SHA256 签名，无需服务端存储） ----------


def _session_secret(cfg: Config) -> str:
    if cfg.h5_session_secret:
        return cfg.h5_session_secret
    base = f"{cfg.api_key}|{cfg.h5_access_code}|wecom-hub-h5"
    return hashlib.sha256(base.encode("utf-8")).hexdigest()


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

    def _h5_enabled() -> bool:
        return bool(cfg.h5_access_code)

    def _err(message: str, status: int = 400) -> web.Response:
        return web.json_response({"ok": False, "error": message}, status=status)

    def _session(request: web.Request) -> dict[str, Any] | None:
        return verify_token(secret, request.cookies.get(COOKIE_NAME))

    def _require(request: web.Request) -> tuple[dict[str, Any] | None, web.Response | None]:
        if not _h5_enabled():
            return None, _err("H5 面板未配置访问码（H5_ACCESS_CODE）", 503)
        session = _session(request)
        if not session:
            return None, _err("请先登录", 401)
        return session, None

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
        """登录前需要选择“我是谁”，仅返回姓名与 userid。"""
        if not _h5_enabled():
            return _err("H5 面板未配置访问码（H5_ACCESS_CODE）", 503)
        users = await hub.app.list_users()
        return web.json_response(
            {"ok": True, "members": [{"userid": u["userid"], "name": u["name"]} for u in users]}
        )

    async def login(request: web.Request) -> web.Response:
        if not _h5_enabled():
            return _err("H5 面板未配置访问码（H5_ACCESS_CODE）", 503)
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        code = str(data.get("code", "")).strip()
        userid = str(data.get("userid", "")).strip()
        users = await hub.app.list_users()
        user = next((u for u in users if u["userid"] == userid), None)
        if not user:
            return _err("成员不存在，请刷新页面重试", 401)
        if not hmac.compare_digest(code.encode("utf-8"), cfg.h5_access_code.encode("utf-8")):
            await _sleep(0.6)  # 简单防爆破
            return _err("访问码不正确", 401)
        token = make_token(secret, user["userid"], user["name"])
        resp = web.json_response({"ok": True, "user": user})
        proto = request.headers.get("X-Forwarded-Proto", "https")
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
        session, error = _require(request)
        if error:
            return error
        assert session is not None
        return web.json_response(
            {"ok": True, "user": {"userid": session["uid"], "name": session.get("name", "")}}
        )

    async def list_reminders(request: web.Request) -> web.Response:
        session, error = _require(request)
        if error:
            return error
        assert session is not None
        rows = hub.store.list_pending(session["uid"], limit=50)
        return web.json_response(
            {
                "ok": True,
                "reminders": [
                    {
                        "id": int(r["id"]),
                        "due_at": int(r["due_at"]),
                        "due_text": hub._fmt_local(int(r["due_at"])),
                        "target_userid": r["target_userid"],
                        "target_name": r["target_name"],
                        "content": r["content"],
                        "repeat": r["repeat"] or "",
                    }
                    for r in rows
                ],
            }
        )

    async def create_reminder(request: web.Request) -> web.Response:
        session, error = _require(request)
        if error:
            return error
        assert session is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        content = str(data.get("content", "")).strip()
        target_userid = str(data.get("target_userid", "")).strip() or session["uid"]
        due_raw = str(data.get("due", "")).strip()
        repeat = "daily" if str(data.get("repeat", "")).strip() == "daily" else None
        if not content:
            return _err("请填写提醒内容")
        if len(content) > 500:
            return _err("提醒内容太长（最多 500 字）")

        users = await hub.app.list_users()
        target = next((u for u in users if u["userid"] == target_userid), None)
        if not target:
            return _err("提醒对象不存在，请刷新页面重试")

        try:
            due_dt = datetime.strptime(due_raw.replace("T", " ")[:16], "%Y-%m-%d %H:%M")
        except ValueError:
            return _err("时间格式不正确，应为 2026-12-25 09:00")
        due_dt = due_dt.replace(tzinfo=hub.tz)
        now = hub.now()
        if repeat == "daily":
            while due_dt <= now:
                due_dt += timedelta(days=1)
        elif due_dt <= now:
            return _err("时间已经过去了，请选择未来的时间")

        rid = hub.store.add_reminder(
            creator=session["uid"],
            target_userid=target["userid"],
            target_name=target["name"],
            content=content,
            due_at=int(due_dt.timestamp()),
            repeat=repeat,
            chattype="h5",
            chatid="",
        )
        log.info("H5 新提醒 #%s：%s → %s @ %s", rid, session["uid"], target["name"], due_dt)
        return web.json_response(
            {"ok": True, "id": rid, "due_text": due_dt.strftime("%Y-%m-%d %H:%M")}
        )

    async def cancel_reminder(request: web.Request) -> web.Response:
        session, error = _require(request)
        if error:
            return error
        assert session is not None
        try:
            rid = int(request.match_info["rid"])
        except ValueError:
            return _err("提醒编号不正确")
        ok = hub.store.cancel_reminder(
            rid, actor=session["uid"], is_admin=hub._is_admin(session["uid"])
        )
        if not ok:
            return _err("没找到可取消的提醒（只能取消自己创建的）", 404)
        log.info("H5 取消提醒 #%s by %s", rid, session["uid"])
        return web.json_response({"ok": True})

    async def broadcast(request: web.Request) -> web.Response:
        session, error = _require(request)
        if error:
            return error
        assert session is not None
        if not hub._can_broadcast(session["uid"]):
            return _err("你没有全员通报权限", 403)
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
            await hub.app.send_text("@all", f"📢 全员通报\n{content}")
        except Exception as exc:  # noqa: BLE001
            log.exception("H5 全员通报失败")
            return _err(f"发送失败：{exc}", 502)
        log.info("H5 全员通报 by %s：%s", session["uid"], content[:60])
        return web.json_response({"ok": True})

    application.router.add_get("/", index)
    application.router.add_get("/favicon.ico", favicon)
    application.router.add_get("/h5/api/members", members)
    application.router.add_post("/h5/api/login", login)
    application.router.add_post("/h5/api/logout", logout)
    application.router.add_get("/h5/api/session", session_info)
    application.router.add_get("/h5/api/reminders", list_reminders)
    application.router.add_post("/h5/api/reminders", create_reminder)
    application.router.add_delete("/h5/api/reminders/{rid}", cancel_reminder)
    application.router.add_post("/h5/api/broadcast", broadcast)


async def _sleep(seconds: float) -> None:
    import asyncio

    await asyncio.sleep(seconds)