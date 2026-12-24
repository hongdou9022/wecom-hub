"""H5 家庭面板：静态页面 + 独立账号登录 + 免企业微信的操作接口。"""

from __future__ import annotations

import base64
import hashlib
import hmac
import html
import json
import logging
import time
from datetime import date, datetime, timedelta
from pathlib import Path
from typing import Any

from aiohttp import web

from .anniversaries import (
    KIND_LABELS,
    anniversary_occurrence,
    anniversary_payload,
    lunar_md_text,
    lunar_to_solar_strict,
)
from .config import Config
from .pins import gen_pin, hash_pin, verify_pin
from .service import REPEAT_LABELS, REPEAT_VALUES, Hub, next_due
from .weather import WeatherError

log = logging.getLogger("wecom_hub.h5")

COOKIE_NAME = "wecom_hub_session"
COOKIE_DAYS = 30
STATIC_DIR = Path(__file__).parent / "static"

# 简单的内存防爆破：同一账号连续失败 5 次锁定 15 分钟
_MAX_FAILS = 5
_LOCK_SECONDS = 15 * 60
_fails: dict[str, list[float]] = {}

ACTION_LABELS = {
    "reminder_create": "创建提醒",
    "reminder_cancel": "取消提醒",
    "reminder_edit": "编辑提醒",
    "reminder_snooze": "稍后提醒",
    "reminder_pause": "暂停提醒",
    "reminder_resume": "恢复提醒",
    "reminder_sent": "发送提醒",
    "reminder_escalated": "未确认通知",
    "broadcast": "全员通报",
    "send_immediate": "即时消息",
    "todo_add": "添加待办",
    "todo_done": "完成待办",
    "todo_undo": "恢复待办",
    "todo_delete": "删除待办",
    "todo_sent": "待办提醒",
    "template_add": "添加模板",
    "template_delete": "删除模板",
    "anniversary_add": "添加纪念日",
    "anniversary_delete": "删除纪念日",
    "anniversary_sent": "纪念日提醒",
    "pin_reset": "重置登录码",
    "pin_change": "修改登录码",
    "weather_update": "天气设置",
    "weather_sent": "天气早报",
}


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


def _confirm_page(title: str, message: str, detail: str = "", ok: bool = True) -> str:
    color = "#12a150" if ok else "#e5484d"
    icon = "✅" if ok else "⚠️"
    return f"""<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{html.escape(title)}</title>
<style>
  body{{margin:0;padding:0;background:#f3f4f8;font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei",sans-serif;color:#1f2430;}}
  .wrap{{max-width:420px;margin:0 auto;padding:80px 20px 20px;text-align:center;}}
  .card{{background:#fff;border-radius:18px;padding:30px 22px;box-shadow:0 4px 18px rgba(20,24,40,.06);}}
  .icon{{font-size:46px;line-height:1;}}
  h1{{font-size:20px;margin:14px 0 8px;color:{color};}}
  p{{font-size:14px;color:#7a8194;line-height:1.6;margin:6px 0;word-break:break-word;}}
  .detail{{margin-top:14px;background:#f7f8fc;border-radius:12px;padding:12px;font-size:14px;color:#1f2430;}}
</style></head><body><div class="wrap"><div class="card">
<div class="icon">{icon}</div><h1>{html.escape(title)}</h1><p>{html.escape(message)}</p>
{('<div class="detail">' + html.escape(detail) + '</div>') if detail else ''}
</div></div></body></html>"""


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

    async def confirm_page(request: web.Request) -> web.Response:
        token = str(request.match_info.get("token", "")).strip()
        row = hub.store.get_by_confirm_token(token) if token else None
        if not row:
            return web.Response(
                text=_confirm_page("链接无效", "没找到对应的提醒，可能链接不完整。", ok=False),
                content_type="text/html",
                status=404,
            )
        if row["status"] != "sent":
            return web.Response(
                text=_confirm_page("提醒还未发送", "这条提醒尚未发出，暂时不用确认。", row["content"], ok=False),
                content_type="text/html",
                status=400,
            )
        if row.get("confirmed_at"):
            when = hub._fmt_local(int(row["confirmed_at"]))
            return web.Response(
                text=_confirm_page("已经确认过啦", f"确认时间：{when}", row["content"]),
                content_type="text/html",
            )
        hub.store.mark_confirmed(int(row["id"]))
        return web.Response(
            text=_confirm_page("已确认完成", "已记录你的确认，感谢反馈！", row["content"]),
            content_type="text/html",
        )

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

    # ---------- 提醒 ----------

    def _reminder_payload(r: dict[str, Any], name_map: dict[str, str]) -> dict[str, Any]:
        confirmed_at = r.get("confirmed_at")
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
            "confirmed": bool(confirmed_at),
            "confirmed_text": hub._fmt_local(int(confirmed_at)) if confirmed_at else "",
        }

    async def list_reminders(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        show_all = request.query.get("all") == "1" and bool(user.get("is_admin"))
        rows = hub.store.list_active(None if show_all else user["userid"], limit=120)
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
        rows = hub.store.list_recent(None if show_all else user["userid"], limit=40)
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        return web.json_response(
            {"ok": True, "history": [_reminder_payload(r, name_map) for r in rows]}
        )

    async def _validate_reminder_fields(
        user: dict[str, Any], data: dict[str, Any], users: list[dict[str, Any]]
    ) -> tuple[str, str, str, int, str | None]:
        """校验并归一化提醒字段，返回 (target_uid, target_name, content, due_ts, repeat)。"""
        content = str(data.get("content", "")).strip()
        target_userid = str(data.get("target_userid", "")).strip() or user["userid"]
        due_raw = str(data.get("due", "")).strip()
        repeat = str(data.get("repeat", "")).strip()
        if repeat in ("", "none"):
            repeat = ""
        if repeat and repeat not in REPEAT_VALUES:
            raise ValueError("重复规则不支持")
        repeat = repeat or None
        if not content:
            raise ValueError("请填写提醒内容")
        if len(content) > 500:
            raise ValueError("提醒内容太长（最多 500 字）")

        if target_userid == "@all":
            if not hub._can_broadcast(user["userid"]):
                raise PermissionError("你没有全员通报权限")
            target_name = "全员"
        else:
            target = next((u for u in users if u["userid"] == target_userid), None)
            if not target:
                raise ValueError("提醒对象不存在，请刷新页面重试")
            target_name = str(target["name"])

        try:
            due_dt = datetime.strptime(due_raw.replace("T", " ")[:16], "%Y-%m-%d %H:%M")
        except ValueError:
            raise ValueError("时间格式不正确，应为 2026-12-25 09:00") from None
        due_dt = due_dt.replace(tzinfo=hub.tz)
        now = hub.now()
        if repeat:
            guard = 0
            while due_dt <= now and guard < 1000:
                due_dt = next_due(due_dt, repeat)
                guard += 1
        elif due_dt <= now:
            raise ValueError("时间已经过去了，请选择未来的时间")
        return target_userid, target_name, content, int(due_dt.timestamp()), repeat

    async def create_reminder(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        users = await _synced_users()
        try:
            target_uid, target_name, content, due_ts, repeat = await _validate_reminder_fields(
                user, data, users
            )
        except PermissionError as exc:
            return _err(str(exc), 403)
        except ValueError as exc:
            return _err(str(exc))
        rid = hub.store.add_reminder(
            creator=user["userid"],
            target_userid=target_uid,
            target_name=target_name,
            content=content,
            due_at=due_ts,
            repeat=repeat,
            chattype="h5",
            chatid="",
        )
        hub.store.add_log(
            user["userid"], "reminder_create",
            f"#{rid} → {target_name} @ {hub._fmt_local(due_ts)}：{content[:120]}",
        )
        log.info("H5 新提醒 #%s：%s → %s @ %s (%s)", rid, user["userid"], target_name, hub._fmt_local(due_ts), repeat or "once")
        return web.json_response(
            {
                "ok": True,
                "id": rid,
                "due_text": hub._fmt_local(due_ts),
                "is_all": target_uid == "@all",
            }
        )

    async def edit_reminder(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            rid = int(request.match_info["rid"])
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        row = hub.store.get_reminder(rid)
        if not row:
            return _err("没找到这条提醒", 404)
        if row["creator"] != user["userid"] and not user.get("is_admin"):
            return _err("只能编辑自己创建的提醒", 403)
        if row["status"] not in ("pending", "paused"):
            return _err("只有待提醒或已暂停的提醒可以编辑")
        users = await _synced_users()
        try:
            target_uid, target_name, content, due_ts, repeat = await _validate_reminder_fields(
                user, data, users
            )
        except PermissionError as exc:
            return _err(str(exc), 403)
        except ValueError as exc:
            return _err(str(exc))
        if row["status"] == "paused" and not repeat:
            return _err("已暂停的提醒必须保留重复规则，请先恢复再修改")
        ok = hub.store.update_reminder(
            rid,
            target_userid=target_uid,
            target_name=target_name,
            content=content,
            due_at=due_ts,
            repeat=repeat,
        )
        if not ok:
            return _err("编辑失败，请刷新重试")
        hub.store.add_log(
            user["userid"], "reminder_edit",
            f"#{rid} → {target_name} @ {hub._fmt_local(due_ts)}：{content[:120]}",
        )
        return web.json_response({"ok": True, "due_text": hub._fmt_local(due_ts)})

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
        hub.store.add_log(user["userid"], "reminder_cancel", f"#{rid}")
        log.info("H5 取消提醒 #%s by %s", rid, user["userid"])
        return web.json_response({"ok": True})

    async def snooze_reminder(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            rid = int(request.match_info["rid"])
            data = await request.json()
        except Exception:  # noqa: BLE001
            data = {}
        try:
            minutes = int(data.get("minutes", 10))
        except (TypeError, ValueError):
            minutes = 10
        ok, result = hub.snooze_reminder(
            rid, user["userid"], minutes, is_admin=bool(user.get("is_admin"))
        )
        if not ok:
            return _err(str(result), 400)
        return web.json_response({"ok": True, "new_id": result})

    async def pause_reminder(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            rid = int(request.match_info["rid"])
        except ValueError:
            return _err("提醒编号不正确")
        ok, msg = hub.pause_reminder(rid, user["userid"], is_admin=bool(user.get("is_admin")))
        if not ok:
            return _err(msg, 400)
        return web.json_response({"ok": True, "message": msg})

    async def resume_reminder(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            rid = int(request.match_info["rid"])
        except ValueError:
            return _err("提醒编号不正确")
        ok, msg = hub.resume_reminder(rid, user["userid"], is_admin=bool(user.get("is_admin")))
        if not ok:
            return _err(msg, 400)
        return web.json_response({"ok": True, "message": msg})

    # ---------- 即时发送 / 全员通报 ----------

    async def send_now(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        target = str(data.get("target_userid", "")).strip()
        content = str(data.get("content", "")).strip()
        if not target:
            return _err("请选择发送对象")
        if not content:
            return _err("请填写发送内容")
        if len(content) > 1000:
            return _err("内容太长（最多 1000 字）")
        try:
            target_name = await hub.send_immediate(user["userid"], target, content)
        except PermissionError as exc:
            return _err(str(exc), 403)
        except ValueError as exc:
            return _err(str(exc), 400)
        except Exception as exc:  # noqa: BLE001
            log.exception("H5 即时发送失败")
            return _err(f"发送失败：{exc}", 502)
        log.info("H5 即时发送 by %s → %s：%s", user["userid"], target_name, content[:60])
        return web.json_response({"ok": True, "target_name": target_name})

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

    # ---------- 共享待办 ----------

    def _todo_payload(t: dict[str, Any], name_map: dict[str, str]) -> dict[str, Any]:
        return {
            "id": int(t["id"]),
            "title": t["title"],
            "creator": t["creator"],
            "creator_name": name_map.get(t["creator"], t["creator"]),
            "assignee_userid": t["assignee_userid"],
            "assignee_name": t["assignee_name"],
            "due_date": t["due_date"],
            "remind_time": t.get("remind_time", ""),
            "done": bool(t["done"]),
            "done_by": t["done_by"],
            "done_by_name": name_map.get(t["done_by"], t["done_by"]),
        }

    async def list_todos(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        rows = hub.store.list_todos(include_done=True)
        return web.json_response({"ok": True, "todos": [_todo_payload(t, name_map) for t in rows]})

    async def create_todo(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        title = str(data.get("title", "")).strip()
        if not title:
            return _err("请填写待办内容")
        if len(title) > 200:
            return _err("待办内容太长（最多 200 字）")
        assignee_uid = str(data.get("assignee_userid", "")).strip()
        assignee_name = ""
        users = await _synced_users()
        if assignee_uid:
            target = next((u for u in users if u["userid"] == assignee_uid), None)
            if not target:
                return _err("指派的成员不存在")
            assignee_name = str(target["name"])
        due_date = str(data.get("due_date", "")).strip()
        if due_date:
            try:
                datetime.strptime(due_date, "%Y-%m-%d")
            except ValueError:
                return _err("日期格式应为 YYYY-MM-DD")
        raw_remind_time = str(data.get("remind_time", "") or "").strip()
        remind_time = ""
        if raw_remind_time:
            remind_time = hub._norm_hhmm(raw_remind_time)
            if not remind_time:
                return _err("提醒时间格式应为 HH:MM，例如 09:00")
            if not due_date:
                return _err("设置提醒时间时请同时选择日期")
        tid = hub.store.add_todo(
            creator=user["userid"],
            title=title,
            assignee_userid=assignee_uid,
            assignee_name=assignee_name,
            due_date=due_date,
            remind_time=remind_time,
        )
        hub.store.add_log(
            user["userid"], "todo_add",
            f"#{tid} {title}" + (f" → {assignee_name}" if assignee_name else "")
            + (f" · {due_date} {remind_time}".rstrip() if due_date else ""),
        )
        row = hub.store.get_todo(tid)
        name_map = {u["userid"]: u["name"] for u in users}
        return web.json_response({"ok": True, "todo": _todo_payload(row, name_map) if row else None})

    async def toggle_todo(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            tid = int(request.match_info["tid"])
        except ValueError:
            return _err("待办编号不正确")
        updated = hub.store.toggle_todo(tid, user["userid"])
        if not updated:
            return _err("没找到这条待办", 404)
        action = "todo_done" if updated["done"] else "todo_undo"
        hub.store.add_log(user["userid"], action, f"#{tid} {updated['title']}")
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        return web.json_response({"ok": True, "todo": _todo_payload(updated, name_map)})

    async def delete_todo(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            tid = int(request.match_info["tid"])
        except ValueError:
            return _err("待办编号不正确")
        row = hub.store.get_todo(tid)
        if not row:
            return _err("没找到这条待办", 404)
        if not hub.store.delete_todo(tid, user["userid"], is_admin=bool(user.get("is_admin"))):
            return _err("只能删除自己创建的待办（管理员可删任意）", 403)
        hub.store.add_log(user["userid"], "todo_delete", f"#{tid} {row['title']}")
        return web.json_response({"ok": True})

    # ---------- 常用模板 ----------

    async def list_templates(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        rows = hub.store.list_templates()
        out = []
        for r in rows:
            out.append(
                {
                    "id": int(r["id"]),
                    "title": r["title"],
                    "content": r["content"],
                    "created_by": r["created_by"],
                    "created_by_name": "系统" if r["created_by"] == "system" else name_map.get(r["created_by"], r["created_by"]),
                }
            )
        return web.json_response({"ok": True, "templates": out})

    async def create_template(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        title = str(data.get("title", "")).strip()
        content = str(data.get("content", "")).strip()
        if not title or not content:
            return _err("请填写模板标题和内容")
        if len(title) > 30:
            return _err("模板标题太长（最多 30 字）")
        if len(content) > 500:
            return _err("模板内容太长（最多 500 字）")
        tid = hub.store.add_template(title, content, user["userid"])
        hub.store.add_log(user["userid"], "template_add", f"#{tid} {title}")
        return web.json_response({"ok": True, "id": tid})

    async def delete_template(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            tid = int(request.match_info["tid"])
        except ValueError:
            return _err("模板编号不正确")
        row = next((t for t in hub.store.list_templates() if int(t["id"]) == tid), None)
        if not row:
            return _err("模板不存在", 404)
        if not hub.store.delete_template(tid, user["userid"], is_admin=bool(user.get("is_admin"))):
            return _err("只能删除自己创建的模板（系统模板需管理员删除）", 403)
        hub.store.add_log(user["userid"], "template_delete", f"#{tid} {row['title']}")
        return web.json_response({"ok": True})

    # ---------- 日历 ----------

    async def calendar_view(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        month = str(request.query.get("month", "")).strip() or hub.now().strftime("%Y-%m")
        try:
            start = datetime.strptime(month, "%Y-%m").replace(tzinfo=hub.tz)
        except ValueError:
            return _err("月份格式应为 YYYY-MM")
        if start.month == 12:
            end = start.replace(year=start.year + 1, month=1)
        else:
            end = start.replace(month=start.month + 1)
        show_all = request.query.get("all") == "1" and bool(user.get("is_admin"))
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}

        days: dict[str, dict[str, list[dict[str, Any]]]] = {}
        def _bucket(key: str) -> dict[str, list[dict[str, Any]]]:
            return days.setdefault(key, {"reminders": [], "todos": [], "anniversaries": []})

        for r in hub.store.list_active(None if show_all else user["userid"], limit=500):
            due_dt = datetime.fromtimestamp(int(r["due_at"]), hub.tz)
            repeat = r["repeat"] or ""
            occurrences: list[datetime] = []
            if r["status"] == "paused":
                if start <= due_dt < end:
                    occurrences.append(due_dt)
            elif repeat:
                cur = due_dt
                guard = 0
                while cur < start and guard < 500:
                    cur = next_due(cur, repeat)
                    guard += 1
                guard = 0
                while cur < end and guard < 62:
                    occurrences.append(cur)
                    cur = next_due(cur, repeat)
                    guard += 1
            elif start <= due_dt < end:
                occurrences.append(due_dt)
            for occ in occurrences:
                key = occ.strftime("%Y-%m-%d")
                _bucket(key)["reminders"].append(
                    {
                        "id": int(r["id"]),
                        "time": occ.strftime("%H:%M"),
                        "target_name": r["target_name"],
                        "content": r["content"],
                        "repeat": repeat,
                        "repeat_label": REPEAT_LABELS.get(repeat, ""),
                        "paused": r["status"] == "paused",
                        "creator": r["creator"],
                        "creator_name": name_map.get(r["creator"], r["creator"]),
                    }
                )
        for t in hub.store.list_todos(include_done=True):
            due_date = t["due_date"] or ""
            if due_date.startswith(month):
                _bucket(due_date)["todos"].append(
                    {
                        "id": int(t["id"]),
                        "title": t["title"],
                        "done": bool(t["done"]),
                        "assignee_name": t["assignee_name"],
                        "remind_time": t.get("remind_time", ""),
                    }
                )
        # 纪念日属于个人：只显示当前登录用户自己创建的
        anniversaries = hub.store.list_anniversaries(user["userid"])
        days_in_month = (end.date() - start.date()).days
        for offset in range(days_in_month):
            day = start.date() + timedelta(days=offset)
            for row in anniversaries:
                occ, _years = anniversary_occurrence(row, day)
                if occ != day:
                    continue
                item = anniversary_payload(row, day, name_map)
                if not item:
                    continue
                _bucket(day.isoformat())["anniversaries"].append(
                    {
                        "id": item["id"],
                        "title": item["title"],
                        "kind": item["kind"],
                        "kind_label": item["kind_label"],
                        "occasion_text": item["occasion_text"],
                        "calendar_type": item["calendar_type"],
                        "lunar_text": item["lunar_text"],
                    }
                )
        return web.json_response({"ok": True, "month": month, "scope": "all" if show_all else "mine", "days": days})

    # ---------- 操作日志 ----------

    async def list_logs(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        if not user.get("is_admin"):
            return _err("需要管理员权限", 403)
        try:
            limit = int(request.query.get("limit", "80"))
        except ValueError:
            limit = 80
        limit = max(1, min(limit, 200))
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        rows = hub.store.list_logs(limit=limit)
        out = []
        for r in rows:
            out.append(
                {
                    "id": int(r["id"]),
                    "time_text": hub._fmt_local(int(r["ts"])),
                    "actor": r["actor"],
                    "actor_name": "系统" if r["actor"] == "system" else name_map.get(r["actor"], r["actor"]),
                    "action": r["action"],
                    "action_label": ACTION_LABELS.get(r["action"], r["action"]),
                    "detail": r["detail"],
                }
            )
        return web.json_response({"ok": True, "logs": out})

    # ---------- 纪念日 ----------

    ANNIV_KINDS = KIND_LABELS

    def _anniversary_payload(row: dict[str, Any], today: date, name_map: dict[str, str]) -> dict[str, Any] | None:
        return anniversary_payload(row, today, name_map)

    async def list_anniversaries(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        today = hub.now().date()
        items = []
        for row in hub.store.list_anniversaries(user["userid"]):
            item = _anniversary_payload(row, today, name_map)
            if item:
                items.append(item)
        items.sort(key=lambda x: (x["days_until"], x["next_date"], x["id"]))
        return web.json_response({"ok": True, "today": today.isoformat(), "anniversaries": items})

    async def create_anniversary(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        title = str(data.get("title", "")).strip()
        date_str = str(data.get("date", "")).strip()
        kind = str(data.get("kind", "anniversary") or "anniversary").strip()
        note = str(data.get("note", "")).strip()
        calendar_type = str(data.get("calendar_type", "solar") or "solar").strip().lower()
        if calendar_type not in ("solar", "lunar"):
            calendar_type = "solar"
        remind_time = hub._norm_hhmm(str(data.get("remind_time", "09:00") or "09:00"))
        if not remind_time:
            return _err("推送时间格式应为 HH:MM，例如 09:00")
        raw_enabled = data.get("remind_enabled", True)
        if isinstance(raw_enabled, str):
            remind_enabled = raw_enabled.strip().lower() not in ("", "0", "false", "off", "no")
        else:
            remind_enabled = bool(raw_enabled)
        if not title:
            return _err("请填写纪念日名称")
        if len(title) > 50:
            return _err("名称太长（最多 50 字）")
        if kind not in ANNIV_KINDS:
            kind = "anniversary"
        if len(note) > 100:
            return _err("备注太长（最多 100 字）")
        lunar_year = lunar_month = lunar_day = None
        is_leap = False
        if calendar_type == "lunar":
            # 勾选农历时，date 的 年-月-日 直接按农历解释（如 1990-01-05 = 农历 1990 年正月初五）
            raw_leap = data.get("is_leap", False)
            if isinstance(raw_leap, str):
                leap = raw_leap.strip().lower() not in ("", "0", "false", "off", "no")
            else:
                leap = bool(raw_leap)
            if date_str:
                try:
                    parsed = datetime.strptime(date_str, "%Y-%m-%d").date()
                except ValueError:
                    return _err("日期格式应为 YYYY-MM-DD")
                if parsed.strftime("%Y-%m-%d") != date_str:
                    return _err("日期无效")
                ly, lm, ld = parsed.year, parsed.month, parsed.day
            else:
                # 兼容旧的按 lunar_year/lunar_month/lunar_day 提交方式
                raw_ly, raw_lm, raw_ld = data.get("lunar_year"), data.get("lunar_month"), data.get("lunar_day")
                if raw_ly in (None, "") or raw_lm in (None, "") or raw_ld in (None, ""):
                    return _err("请填写日期")
                try:
                    ly, lm, ld = int(raw_ly), int(raw_lm), int(raw_ld)
                except (TypeError, ValueError):
                    return _err("日期格式不正确")
            if not (1900 <= ly <= 2099):
                return _err("农历年份需在 1900–2099 之间")
            if not (1 <= lm <= 12) or not (1 <= ld <= 30):
                return _err("农历月份需为 1–12，日期需为 1–30")
            conv = lunar_to_solar_strict(ly, lm, ld, leap)
            if conv is None:
                if leap and lunar_to_solar_strict(ly, lm, 1, True) is None:
                    return _err(f"农历 {ly} 年没有闰{lm}月，请取消勾选「闰月」")
                return _err(f"农历 {ly} 年{lm}月没有{ld}日，请检查日期")
            date_str = conv.isoformat()
            lunar_year, lunar_month, lunar_day, is_leap = ly, lm, ld, leap
        else:
            if not date_str:
                return _err("请填写日期")
            try:
                parsed = datetime.strptime(date_str, "%Y-%m-%d").date()
            except ValueError:
                return _err("日期格式应为 YYYY-MM-DD")
            if parsed.strftime("%Y-%m-%d") != date_str:
                return _err("日期无效")
        anniv_id = hub.store.add_anniversary(
            creator=user["userid"], title=title, date=date_str, kind=kind, note=note,
            calendar_type=calendar_type, lunar_year=lunar_year, lunar_month=lunar_month,
            lunar_day=lunar_day, is_leap=is_leap, remind_time=remind_time,
            remind_enabled=remind_enabled,
        )
        type_label = "农历" if calendar_type == "lunar" else "公历"
        if calendar_type == "lunar":
            date_label = "农历" + lunar_md_text(int(lunar_month), int(lunar_day), bool(is_leap))
        else:
            date_label = date_str
        hub.store.add_log(
            user["userid"], "anniversary_add",
            f"#{anniv_id} {title} · {date_label} · {type_label} · 当天 {remind_time if remind_enabled else '不推送'}",
        )
        row = hub.store.get_anniversary(anniv_id)
        users = await _synced_users()
        name_map = {u["userid"]: u["name"] for u in users}
        now = hub.now()
        payload = _anniversary_payload(row, now.date(), name_map) if row else None
        # 新建时若今天就是纪念日且已过今天的推送时间，今天不再补推，避免刚添加就打扰自己
        if (
            row and payload and payload["is_today"] and remind_enabled
            and now.strftime("%H:%M") >= remind_time
        ):
            hub.store.mark_anniversary_notified(anniv_id, now.date().isoformat())
            row = hub.store.get_anniversary(anniv_id)
            payload = _anniversary_payload(row, now.date(), name_map) if row else None
        return web.json_response({"ok": True, "anniversary": payload})

    async def delete_anniversary(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        try:
            aid = int(request.match_info["aid"])
        except ValueError:
            return _err("纪念日编号不正确")
        row = hub.store.get_anniversary(aid)
        if not row:
            return _err("纪念日不存在", 404)
        if not hub.store.delete_anniversary(aid, user["userid"], is_admin=bool(user.get("is_admin"))):
            return _err("只能删除自己创建的纪念日（管理员可删任意）", 403)
        hub.store.add_log(user["userid"], "anniversary_delete", f"#{aid} {row['title']} · {row['date']}")
        return web.json_response({"ok": True})

    # ---------- 天气推送设置 ----------

    async def get_weather(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        return web.json_response({"ok": True, "weather": hub.get_weather_settings()})

    async def admin_weather(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        if not user.get("is_admin"):
            return _err("需要管理员权限", 403)
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return _err("请求格式错误")
        enabled_raw = data.get("enabled", False)
        enabled = enabled_raw in (True, 1, "1", "true", "yes", "on")
        times = data.get("times") if isinstance(data.get("times"), list) else None
        cities = data.get("cities") if isinstance(data.get("cities"), list) else None
        time_str = str(data.get("time", "")).strip()
        city = str(data.get("city", "")).strip()
        try:
            weather = await hub.update_weather_settings(
                enabled=enabled, times=times, cities=cities, time_str=time_str, city=city
            )
        except WeatherError as exc:
            return _err(str(exc))
        city_text = "、".join(c["name"] for c in weather["cities"])
        time_text = "、".join(weather["times"])
        hub.store.add_log(
            user["userid"], "weather_update",
            f"{'开启' if enabled else '关闭'} · {time_text} · {city_text}",
        )
        return web.json_response({"ok": True, "weather": weather})

    async def admin_weather_send(request: web.Request) -> web.Response:
        user, error = await _auth(request)
        if error:
            return error
        assert user is not None
        if not user.get("is_admin"):
            return _err("需要管理员权限", 403)
        try:
            text = await hub.send_weather_now(user["userid"])
        except WeatherError as exc:
            return _err(str(exc))
        except Exception as exc:  # noqa: BLE001
            log.exception("立即发送天气失败")
            return _err(f"发送失败：{exc}")
        return web.json_response({"ok": True, "text": text})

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
        hub.store.add_log(user["userid"], "pin_change", "修改了自己的登录码")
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
        hub.store.add_log(user["userid"], "pin_reset", f"重置了 {target['name']} 的登录码")
        log.info("管理员 %s 重置了 %s 的 H5 登录码", user["userid"], target_uid)
        return web.json_response(
            {"ok": True, "userid": target_uid, "name": target["name"], "pin": pin}
        )

    application.router.add_get("/", index)
    application.router.add_get("/favicon.ico", favicon)
    application.router.add_get("/c/{token}", confirm_page)
    application.router.add_get("/h5/api/members", members)
    application.router.add_post("/h5/api/login", login)
    application.router.add_post("/h5/api/logout", logout)
    application.router.add_get("/h5/api/session", session_info)
    application.router.add_get("/h5/api/reminders", list_reminders)
    application.router.add_post("/h5/api/reminders", create_reminder)
    application.router.add_post("/h5/api/reminders/{rid}", edit_reminder)
    application.router.add_delete("/h5/api/reminders/{rid}", cancel_reminder)
    application.router.add_post("/h5/api/reminders/{rid}/snooze", snooze_reminder)
    application.router.add_post("/h5/api/reminders/{rid}/pause", pause_reminder)
    application.router.add_post("/h5/api/reminders/{rid}/resume", resume_reminder)
    application.router.add_get("/h5/api/history", history)
    application.router.add_post("/h5/api/send", send_now)
    application.router.add_post("/h5/api/broadcast", broadcast)
    application.router.add_get("/h5/api/todos", list_todos)
    application.router.add_post("/h5/api/todos", create_todo)
    application.router.add_post("/h5/api/todos/{tid}/toggle", toggle_todo)
    application.router.add_delete("/h5/api/todos/{tid}", delete_todo)
    application.router.add_get("/h5/api/templates", list_templates)
    application.router.add_post("/h5/api/templates", create_template)
    application.router.add_delete("/h5/api/templates/{tid}", delete_template)
    application.router.add_get("/h5/api/calendar", calendar_view)
    application.router.add_get("/h5/api/anniversaries", list_anniversaries)
    application.router.add_post("/h5/api/anniversaries", create_anniversary)
    application.router.add_delete("/h5/api/anniversaries/{aid}", delete_anniversary)
    application.router.add_get("/h5/api/logs", list_logs)
    application.router.add_get("/h5/api/weather", get_weather)
    application.router.add_post("/h5/api/admin/weather", admin_weather)
    application.router.add_post("/h5/api/admin/weather/send", admin_weather_send)
    application.router.add_post("/h5/api/me/pin", change_own_pin)
    application.router.add_get("/h5/api/admin/users", admin_users)
    application.router.add_post("/h5/api/admin/users/{userid}/pin", admin_reset_pin)