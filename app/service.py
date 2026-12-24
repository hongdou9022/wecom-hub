"""指令处理、定时提醒调度与对话应答。"""

from __future__ import annotations

import asyncio
import json
import logging
import os
import re
import time
from dataclasses import dataclass
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any
from zoneinfo import ZoneInfo

from aibot import WSClient, generate_req_id

from .config import Config
from .parser import ParseError, ReminderCommand, parse_reminder, strip_leading_mentions
from .store import Store
from .wecom_app import WeComApp

log = logging.getLogger("wecom_hub.service")

HELP_TEXT = """🤖 **小云助手** 使用说明

**定时提醒**（发给机器人或在群里 @机器人）
• `提醒 张三 明天 9:00 交房租`
• `提醒 张三 10分钟后 喝水`
• `提醒 张三 12月25日 09:00 开会`
• `提醒 张三 每天 8:00 吃药`
• `提醒 明天 9:00 交房租`（不写人 = 提醒自己）
• `提醒列表` / `取消提醒 3`

**全员通报**
• `通知 明天上午停水，请提前储水`
• `公告 周六家庭聚餐改到晚上 6 点`

**其他**
• `我是谁` 查看自己的 userid
• `帮助` 显示本说明"""

HEARTBEAT_FILE = "/tmp/heartbeat"


@dataclass
class _Faq:
    mtime: float = 0.0
    rules: list[tuple[str, str]] | None = None


class Hub:
    def __init__(self, cfg: Config, store: Store, app: WeComApp, ws: WSClient) -> None:
        self.cfg = cfg
        self.store = store
        self.app = app
        self.ws = ws
        self.tz = ZoneInfo(cfg.tz)
        self._faq = _Faq()

    # ---------- 基础工具 ----------

    def now(self) -> datetime:
        return datetime.now(self.tz)

    @staticmethod
    def touch_heartbeat() -> None:
        try:
            with open(HEARTBEAT_FILE, "w", encoding="utf-8") as fh:
                fh.write(str(time.time()))
        except OSError:
            pass

    async def _reply(self, frame: dict[str, Any], content: str) -> None:
        text = (content or "").strip() or "（空）"
        try:
            await self.ws.reply_stream(frame, generate_req_id("stream"), text[:3800], True)
        except Exception:  # noqa: BLE001
            log.exception("回复消息失败")

    def _is_admin(self, userid: str) -> bool:
        return userid in self.cfg.admin_userids

    def _can_broadcast(self, userid: str) -> bool:
        if self.cfg.allow_all_broadcast:
            return True
        return self._is_admin(userid)

    def _fmt_local(self, ts: int) -> str:
        return datetime.fromtimestamp(ts, self.tz).strftime("%Y-%m-%d %H:%M")

    def _load_faq(self) -> list[tuple[str, str]]:
        path = Path(self.cfg.faq_path)
        try:
            mtime = path.stat().st_mtime
        except OSError:
            self._faq = _Faq()
            return []
        if self._faq.rules is not None and mtime == self._faq.mtime:
            return self._faq.rules
        rules: list[tuple[str, str]] = []
        try:
            data = json.loads(path.read_text(encoding="utf-8"))
            for item in data if isinstance(data, list) else data.get("rules", []):
                keyword = str(item.get("keyword", "")).strip()
                reply = str(item.get("reply", "")).strip()
                if keyword and reply:
                    rules.append((keyword, reply))
        except Exception:  # noqa: BLE001
            log.exception("读取 FAQ 配置失败：%s", path)
        self._faq = _Faq(mtime=mtime, rules=rules)
        return rules

    # ---------- 企业微信机器人回调 ----------

    async def on_authenticated(self) -> None:
        log.info("智能机器人长连接认证成功")
        self.touch_heartbeat()
        # 预热 token 和通讯录，提前暴露配置问题
        if self.app.ready:
            try:
                await self.app.get_token()
                await self.app.list_users(force_refresh=True)
            except Exception as exc:  # noqa: BLE001
                log.warning("自建应用凭据预热失败：%s", exc)

    async def on_disconnected(self, reason: str = "") -> None:
        log.warning("长连接断开：%s", reason)

    async def on_reconnecting(self, attempt: int) -> None:
        log.warning("长连接重连中（第 %s 次）", attempt)

    async def on_enter_chat(self, frame: dict[str, Any]) -> None:
        try:
            await self.ws.reply_welcome(
                frame,
                {"msgtype": "text", "text": {"content": "你好，我是小云助手～\n\n" + HELP_TEXT}},
            )
        except Exception:  # noqa: BLE001
            log.exception("发送欢迎语失败")

    async def on_unsupported(self, frame: dict[str, Any]) -> None:
        await self._reply(frame, "目前只认文字指令，发「帮助」查看用法。")

    async def on_text(self, frame: dict[str, Any]) -> None:
        body = frame.get("body", {}) or {}
        sender = str((body.get("from") or {}).get("userid", ""))
        chattype = str(body.get("chattype", "single"))
        chatid = str(body.get("chatid", "") or "")
        raw = str((body.get("text") or {}).get("content", ""))
        text = strip_leading_mentions(raw)
        try:
            await self._handle_text(frame, sender, chattype, chatid, text)
        except ParseError as exc:
            await self._reply(frame, f"⚠️ {exc}")
        except Exception as exc:  # noqa: BLE001
            log.exception("处理消息失败：%r", text)
            await self._reply(frame, f"❌ 处理失败：{exc}")

    # ---------- 指令路由 ----------

    async def _handle_text(
        self, frame: dict[str, Any], sender: str, chattype: str, chatid: str, text: str
    ) -> None:
        cmd = text.strip()
        if not cmd:
            await self._reply(frame, "发「帮助」查看用法。")
            return
        low = cmd.lower()

        if low in {"帮助", "help", "?", "？", "菜单", "h"} or cmd.startswith("帮助"):
            await self._reply(frame, HELP_TEXT)
            return

        if cmd in {"ping", "PING"}:
            await self._reply(frame, "pong 🏓")
            return

        if cmd in {"我是谁", "谁", "id", "ID", "我的id"}:
            role = "（管理员）" if self._is_admin(sender) else ""
            await self._reply(frame, f"你的 userid：`{sender}` {role}")
            return

        if cmd.startswith(("提醒列表", "我的提醒", "列表")):
            await self._reply(frame, self._format_reminder_list(sender))
            return

        m = re.match(r"^(?:取消提醒|取消|删除提醒)\s*#?(\d+)\s*$", cmd)
        if m:
            rid = int(m.group(1))
            ok = self.store.cancel_reminder(rid, actor=sender, is_admin=self._is_admin(sender))
            await self._reply(frame, f"✅ 已取消提醒 #{rid}" if ok else f"没找到可取消的提醒 #{rid}（只能取消自己创建的待提醒项）。")
            return

        m = re.match(r"^(?:提醒我?|定时)\s*(?P<rest>.+)$", cmd, re.S)
        if m:
            await self._create_reminder(frame, sender, chattype, chatid, m.group("rest").strip())
            return

        m = re.match(r"^(?:通知|广播|通报|全员|公告)\s*(?P<rest>.+)$", cmd, re.S)
        if m:
            await self._broadcast(frame, sender, m.group("rest").strip())
            return

        # 自定义关键词应答（/data/faq.json）
        for keyword, reply in self._load_faq():
            if keyword.casefold() in cmd.casefold():
                await self._reply(frame, reply)
                return

        await self._reply(frame, "没看懂这条指令～发「帮助」查看用法，例如：\n`提醒 张三 明天 9:00 交房租`")

    async def _create_reminder(
        self, frame: dict[str, Any], sender: str, chattype: str, chatid: str, body_text: str
    ) -> None:
        users = await self.app.list_users()
        me = next((u for u in users if u["userid"] == sender), None)
        sender_name = me["name"] if me else sender
        if not any(u["userid"] == sender for u in users):
            users = [*users, {"userid": sender, "name": sender_name}]
        now = self.now()
        parsed: ReminderCommand = parse_reminder(body_text, sender, sender_name, users, now)
        if parsed.due <= now + timedelta(seconds=1):
            await self._reply(frame, f"⚠️ 时间已经过去了：{parsed.due.strftime('%Y-%m-%d %H:%M')}，请重新设置。")
            return
        rid = self.store.add_reminder(
            creator=sender,
            target_userid=parsed.target_userid,
            target_name=parsed.target_name,
            content=parsed.content,
            due_at=int(parsed.due.timestamp()),
            repeat=parsed.repeat,
            chattype=chattype,
            chatid=chatid,
        )
        repeat_note = "（每天重复）" if parsed.repeat == "daily" else ""
        await self._reply(
            frame,
            f"✅ 已设置提醒 **#{rid}**{repeat_note}\n"
            f"• 时间：{parsed.due.strftime('%Y-%m-%d %H:%M')}（{self.cfg.tz}）\n"
            f"• 对象：{parsed.target_name}\n"
            f"• 内容：{parsed.content}",
        )

    async def _broadcast(self, frame: dict[str, Any], sender: str, content: str) -> None:
        if not self._can_broadcast(sender):
            await self._reply(frame, "⚠️ 你没有全员通报权限（需要管理员在 ADMIN_USERIDS 中配置，或开启 ALLOW_ALL_BROADCAST）。")
            return
        if not content:
            await self._reply(frame, "请写上通报内容，例如：通知 明天上午停水，请提前储水")
            return
        try:
            await self.app.send_markdown("@all", f"📢 **全员通报**\n{content}")
        except Exception as exc:  # noqa: BLE001
            log.exception("全员通报发送失败")
            await self._reply(frame, f"❌ 全员通报发送失败：{exc}")
            return
        preview = content if len(content) <= 60 else content[:60] + "…"
        await self._reply(frame, f"✅ 已向全员通报：{preview}")

    def _format_reminder_list(self, sender: str) -> str:
        show_all = self._is_admin(sender) and bool(self.cfg.admin_userids)
        rows = self.store.list_pending(None if show_all else sender, limit=30)
        if not rows:
            return "📭 目前没有待提醒的事项。"
        lines = ["📋 **待提醒事项**"]
        for r in rows:
            repeat = "（每天）" if r["repeat"] == "daily" else ""
            lines.append(
                f"`#{r['id']}` {self._fmt_local(r['due_at'])} → {r['target_name']}：{r['content']}{repeat}"
            )
        return "\n".join(lines)

    # ---------- 定时调度 ----------

    async def scheduler_loop(self, stop: asyncio.Event) -> None:
        log.info("提醒调度器已启动")
        while not stop.is_set():
            try:
                await self.process_due()
            except Exception:  # noqa: BLE001
                log.exception("处理到期提醒失败")
            self.touch_heartbeat()
            try:
                await asyncio.wait_for(stop.wait(), timeout=5)
            except asyncio.TimeoutError:
                pass
        log.info("提醒调度器已停止")

    async def process_due(self) -> None:
        now_ts = int(time.time())
        for row in self.store.due_reminders(now_ts):
            rid = int(row["id"])
            due_dt = datetime.fromtimestamp(int(row["due_at"]), self.tz)
            content = (
                f"⏰ **定时提醒**\n{row['content']}\n\n"
                f"> 由小云助手发送 · 原定 {due_dt.strftime('%m-%d %H:%M')}"
            )
            try:
                await self.app.send_markdown(row["target_userid"], content)
            except Exception as exc:  # noqa: BLE001
                retries = int(row["retries"]) + 1
                self.store.mark_retry(rid, retries, now_ts + 60 * retries)
                log.warning("提醒 #%s 发送失败（第 %s 次）：%s", rid, retries, exc)
                continue

            self.store.mark_sent(rid)
            log.info("提醒 #%s 已发送给 %s（%s）", rid, row["target_name"], row["target_userid"])

            if row["repeat"] == "daily":
                next_due = due_dt + timedelta(days=1)
                self.store.add_reminder(
                    creator=row["creator"],
                    target_userid=row["target_userid"],
                    target_name=row["target_name"],
                    content=row["content"],
                    due_at=int(next_due.timestamp()),
                    repeat="daily",
                    chattype=row["chattype"],
                    chatid=row["chatid"],
                )

            if self.cfg.notify_creator and row["creator"] != row["target_userid"]:
                try:
                    await self.ws.send_message(
                        row["creator"],
                        {
                            "chat_type": 1,
                            "msgtype": "markdown",
                            "markdown": {"content": f"✅ 已提醒 **{row['target_name']}**：{row['content']}"},
                        },
                    )
                except Exception as exc:  # noqa: BLE001
                    log.warning("通知创建者失败：%s", exc)