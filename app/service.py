"""指令处理、定时提醒调度、天气早报、回执确认与对话应答。"""

from __future__ import annotations

import asyncio
import calendar
import json
import logging
import re
import time
from dataclasses import dataclass
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any
from zoneinfo import ZoneInfo

import aiohttp
from aibot import WSClient, generate_req_id

from .anniversaries import anniversary_message, anniversary_payload
from .config import Config
from .parser import ParseError, ReminderCommand, parse_reminder, parse_time_prefix, strip_leading_mentions
from .pins import gen_pin, hash_pin
from .store import Store
from .weather import (
    WeatherError,
    fetch_weather_bundle,
    lookup_city,
    next_daily_at,
)
from .wecom_app import WeComApp

log = logging.getLogger("wecom_hub.service")

RULE = "━━━━━━━━━━━━━━"


def format_card(title: str, body: str, footer: str = "") -> str:
    """统一的纯文本卡片排版（不依赖 markdown，微信/企微均正常显示）。"""
    lines = [title, RULE, body.strip()]
    if footer.strip():
        lines.extend([RULE, footer.strip()])
    return "\n".join(lines)


HELP_TEXT = """🤖 小云助手 · 使用说明
━━━━━━━━━━━━━━
⏰ 定时提醒
• 提醒 张三 明天 9:00 交房租
• 提醒 张三 10分钟后 喝水
• 提醒 张三 每天 8:00 吃药
• 提醒 张三 每周 9:00 开周会
• 提醒 张三 每月 9:00 交房租
• 提醒 张三 工作日 8:30 打卡
• 提醒 全员 明天 9:00 大扫除
• 提醒 明天 9:00 交房租（不写人 = 提醒自己）
• 提醒列表 / 取消提醒 3 / 暂停提醒 3 / 恢复提醒 3

📨 立即发送
• 发 张三 今晚不回家吃饭
• 通知 明天上午停水，请提前储水（立即全员）
• 通知 明天 9:00 停水（定时全员）
• 收到提醒后回：稍后 10分钟

✅ 共享待办
• 待办 买菜 / 待办 张三 交房租
• 待办列表 / 完成 2

🌤 其他
• 天气：查看最新天气
• 我是谁：查看自己的 userid
• 帮助：显示本说明"""

REPEAT_LABELS = {
    "daily": "每天",
    "weekly": "每周",
    "monthly": "每月",
    "workdays": "工作日",
}
REPEAT_VALUES = set(REPEAT_LABELS)
_ALL_TARGET_NAMES = {"所有人", "全员", "大家", "全体", "全部"}
HEARTBEAT_FILE = "/tmp/heartbeat"


def next_due(due_dt: datetime, repeat: str) -> datetime:
    """按重复规则计算下一次触发时间。"""
    if repeat == "daily":
        return due_dt + timedelta(days=1)
    if repeat == "weekly":
        return due_dt + timedelta(days=7)
    if repeat == "monthly":
        year = due_dt.year + (1 if due_dt.month == 12 else 0)
        month = 1 if due_dt.month == 12 else due_dt.month + 1
        day = min(due_dt.day, calendar.monthrange(year, month)[1])
        return due_dt.replace(year=year, month=month, day=day)
    if repeat == "workdays":
        nxt = due_dt + timedelta(days=1)
        while nxt.weekday() >= 5:
            nxt += timedelta(days=1)
        return nxt
    return due_dt + timedelta(days=1)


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
        self._http: aiohttp.ClientSession | None = None
        self._anniv_retry: dict[int, int] = {}
        self._todo_retry: dict[int, int] = {}
        self._init_weather_settings()

    # ---------- 基础工具 ----------

    def now(self) -> datetime:
        return datetime.now(self.tz)

    def _get_http(self) -> aiohttp.ClientSession:
        if self._http is None or self._http.closed:
            self._http = aiohttp.ClientSession(
                timeout=aiohttp.ClientTimeout(total=20),
                headers={"User-Agent": "wecom-hub/1.0"},
            )
        return self._http

    async def close(self) -> None:
        if self._http is not None and not self._http.closed:
            await self._http.close()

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

    async def user_name(self, userid: str) -> str:
        users = await self.app.list_users()
        for u in users:
            if u["userid"] == userid:
                return u["name"]
        return userid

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

    # ---------- 天气推送设置（多城市 / 多时间） ----------

    @staticmethod
    def _norm_hhmm(value: str) -> str | None:
        m = re.match(r"^(\d{1,2}):(\d{2})$", value.strip())
        if not m:
            return None
        hour, minute = int(m.group(1)), int(m.group(2))
        if hour > 23 or minute > 59:
            return None
        return f"{hour:02d}:{minute:02d}"

    def _weather_cities(self) -> list[dict[str, str]]:
        raw = self.store.get_setting("weather_cities")
        if raw:
            try:
                data = json.loads(raw)
                out: list[dict[str, str]] = []
                for item in data if isinstance(data, list) else []:
                    if isinstance(item, dict):
                        cid = str(item.get("id", "")).strip()
                        name = str(item.get("name", "")).strip()
                        if cid:
                            out.append({"id": cid, "name": name or cid})
                if out:
                    return out
            except Exception:  # noqa: BLE001
                log.warning("weather_cities 配置解析失败，回退到旧配置")
        city_id = self.store.get_setting("weather_city_id", self.cfg.qweather_city) or self.cfg.qweather_city
        city_name = self.store.get_setting("weather_city_name", self.cfg.qweather_city_name) or self.cfg.qweather_city_name
        return [{"id": city_id, "name": city_name}]

    def _weather_times(self) -> list[str]:
        raw = self.store.get_setting("weather_times")
        if raw:
            try:
                data = json.loads(raw)
                times = []
                for item in data if isinstance(data, list) else []:
                    norm = self._norm_hhmm(str(item))
                    if norm and norm not in times:
                        times.append(norm)
                if times:
                    return times
            except Exception:  # noqa: BLE001
                log.warning("weather_times 配置解析失败，回退到旧配置")
        legacy = self.store.get_setting("weather_time", self.cfg.weather_time) or self.cfg.weather_time
        norm = self._norm_hhmm(legacy) or "07:30"
        return [norm]

    def _save_weather_cities(self, cities: list[dict[str, str]]) -> None:
        self.store.set_setting("weather_cities", json.dumps(cities, ensure_ascii=False))

    def _save_weather_times(self, times: list[str]) -> None:
        self.store.set_setting("weather_times", json.dumps(times, ensure_ascii=False))

    def _init_weather_settings(self) -> None:
        if self.store.get_setting("weather_enabled") is None:
            enabled = "1" if (self.cfg.weather_ready and self.cfg.weather_enabled) else "0"
            self.store.set_setting("weather_enabled", enabled)
        migrated = False
        if self.store.get_setting("weather_cities") is None:
            city_id = self.store.get_setting("weather_city_id", self.cfg.qweather_city) or self.cfg.qweather_city
            city_name = self.store.get_setting("weather_city_name", self.cfg.qweather_city_name) or self.cfg.qweather_city_name
            self._save_weather_cities([{"id": city_id, "name": city_name}])
            migrated = True
        if self.store.get_setting("weather_times") is None:
            times: list[str] = []
            for item in (self.cfg.weather_times or (self.cfg.weather_time,)):
                norm = self._norm_hhmm(str(item))
                if norm and norm not in times:
                    times.append(norm)
            if not times:
                times = ["07:30"]
            self._save_weather_times(times)
            migrated = True
        if migrated or self.store.get_setting("weather_next_at") is None:
            self._recalc_weather_next()

    def _recalc_weather_next(self) -> int:
        times = self._weather_times() or ["07:30"]
        now = self.now()
        cands = []
        for hhmm in times:
            try:
                cands.append(next_daily_at(now, hhmm))
            except Exception:  # noqa: BLE001
                continue
        nxt = min(cands) if cands else next_daily_at(now, "07:30")
        ts = int(nxt.timestamp())
        self.store.set_setting("weather_next_at", str(ts))
        return ts

    def get_weather_settings(self) -> dict[str, Any]:
        cities = self._weather_cities()
        times = self._weather_times()
        next_at = int(self.store.get_setting("weather_next_at", "0") or 0)
        first = cities[0] if cities else {"id": "", "name": ""}
        return {
            "enabled": self.store.get_setting("weather_enabled", "0") == "1",
            "times": times,
            "time": times[0] if times else "",
            "cities": cities,
            "city_id": first["id"],
            "city_name": first["name"],
            "next_at": next_at,
            "next_text": self._fmt_local(next_at) if next_at else "",
            "configured": self.cfg.weather_ready,
        }

    async def update_weather_settings(
        self,
        *,
        enabled: bool,
        times: list[str] | None = None,
        cities: list[Any] | None = None,
        time_str: str = "",
        city: str = "",
    ) -> dict[str, Any]:
        # 兼容旧调用：time_str / city 单个值
        raw_times: list[str] = []
        if times is not None:
            raw_times = [str(t).strip() for t in times if str(t).strip()]
        elif time_str.strip():
            raw_times = [time_str.strip()]
        else:
            raw_times = self._weather_times()
        norm_times: list[str] = []
        for item in raw_times:
            norm = self._norm_hhmm(item)
            if not norm:
                raise WeatherError("时间格式应为 HH:MM，例如 07:30")
            if norm not in norm_times:
                norm_times.append(norm)
        if not norm_times:
            raise WeatherError("至少配置一个发送时间")
        if len(norm_times) > 8:
            raise WeatherError("发送时间最多配置 8 个")

        raw_cities: list[Any]
        if cities is not None:
            raw_cities = [c for c in cities if (str(c).strip() if not isinstance(c, dict) else str(c.get("id", "") or c.get("name", "")).strip())]
        elif city.strip():
            raw_cities = [city]
        else:
            raw_cities = self._weather_cities()
        if not raw_cities:
            raise WeatherError("至少配置一个城市")
        if len(raw_cities) > 8:
            raise WeatherError("城市最多配置 8 个")
        if enabled and not self.cfg.weather_ready:
            raise WeatherError("未配置 QWEATHER_API_KEY，无法开启天气推送")

        existing = self._weather_cities()
        by_alias: dict[str, dict[str, str]] = {}
        for c in existing:
            by_alias[c["id"]] = c
            by_alias[c["name"]] = c
        resolved: list[dict[str, str]] = []
        for item in raw_cities:
            if isinstance(item, dict):
                cid = str(item.get("id", "")).strip()
                name = str(item.get("name", "")).strip()
                if not cid:
                    if not name:
                        continue
                    if not self.cfg.weather_ready:
                        raise WeatherError("未配置 QWEATHER_API_KEY，无法查询城市")
                    cid, resolved_name = await lookup_city(self._get_http(), self.cfg.qweather_api_key, name)
                    name = resolved_name
                city_obj = {"id": cid, "name": name or cid}
            else:
                keyword = str(item).strip()
                if not keyword:
                    continue
                hit = by_alias.get(keyword)
                if hit:
                    city_obj = hit
                else:
                    if not self.cfg.weather_ready:
                        raise WeatherError("未配置 QWEATHER_API_KEY，无法查询城市")
                    cid, display = await lookup_city(self._get_http(), self.cfg.qweather_api_key, keyword)
                    city_obj = {"id": cid, "name": display}
            if all(c["id"] != city_obj["id"] for c in resolved):
                resolved.append(city_obj)
        if not resolved:
            raise WeatherError("至少配置一个有效城市")

        self.store.set_setting("weather_enabled", "1" if enabled else "0")
        self._save_weather_times(norm_times)
        self._save_weather_cities(resolved)
        self._recalc_weather_next()
        self.touch_heartbeat()
        return self.get_weather_settings()

    @staticmethod
    def _s(value: Any, default: str = "") -> str:
        if value is None:
            return default
        s = str(value).strip()
        return s if s else default

    @staticmethod
    def _clock(value: Any) -> str:
        s = str(value or "").strip()
        if len(s) >= 16 and "T" in s:
            return s[11:16]
        return s

    @staticmethod
    def _warning_time(value: Any) -> str:
        s = str(value or "").strip()
        if len(s) >= 16 and "T" in s:
            return f"{s[5:10]} {s[11:16]}"
        return ""

    @staticmethod
    def _uv_text(value: Any) -> str:
        try:
            n = int(float(str(value)))
        except (TypeError, ValueError):
            return ""
        if n <= 2:
            return "最弱"
        if n <= 4:
            return "弱"
        if n <= 6:
            return "中等"
        if n <= 8:
            return "强"
        if n <= 10:
            return "很强"
        return "极强"

    @staticmethod
    def _wind_str(dirc: Any, scale: Any) -> str:
        d = str(dirc or "").strip()
        s = str(scale or "").strip()
        if d and s:
            return f"{d} {s} 级"
        return d or (f"{s} 级" if s else "")

    @staticmethod
    def _short_tip(text: str, max_len: int = 14) -> str:
        first = re.split(r"[。；;]", str(text or "").strip())[0]
        clauses = [c.strip() for c in re.split(r"[，,、]", first) if c.strip()]
        tip = ""
        for clause in clauses:
            if any(k in clause for k in ("建议", "注意", "请", "不宜", "可", "适", "需要", "避免")):
                tip = clause
                break
        if not tip and clauses:
            tip = clauses[0]
        if len(tip) > max_len:
            tip = tip[: max_len - 1] + "…"
        return tip

    def _index_line(
        self, indices: list[dict[str, Any]], keys: tuple[str, ...], icon: str, label: str,
        with_tip: bool = True,
    ) -> str:
        item = None
        for key in keys:
            for it in indices or []:
                if key in str(it.get("name", "")):
                    item = it
                    break
            if item:
                break
        if not item:
            return ""
        cat = self._s(item.get("category"))
        if not cat:
            return ""
        tip = self._short_tip(item.get("text", "")) if with_tip else ""
        if tip and cat not in tip and tip not in cat:
            return f"{icon} {label}：{cat}，{tip}"
        return f"{icon} {label}：{cat}"

    def _air_line(self, air: dict[str, Any]) -> str:
        aqi = self._s(air.get("aqi"))
        if not aqi:
            return ""
        cat = self._s(air.get("category"))
        primary = self._s(air.get("primary"))
        line = "💨 空气质量"
        if cat:
            line += f" {cat} ·"
        line += f" AQI {aqi}"
        if primary and primary not in ("无", "-", "NA", "N/A"):
            line += f"（首要 {primary}）"
        return line

    def _weather_city_text(self, bundle: dict[str, Any], *, compact: bool = False) -> str:
        now = bundle.get("now") or {}
        days = bundle.get("daily") or []
        today = days[0] if days else {}
        tomorrow = days[1] if len(days) > 1 else None
        air = bundle.get("air") or {}
        indices = bundle.get("indices") or []
        warnings = bundle.get("warnings") or []

        def day_text(day: dict[str, Any]) -> str:
            d = self._s(day.get("textDay"))
            n = self._s(day.get("textNight"))
            if d and n and n != d:
                return f"{d}转{n}"
            return d or n

        def day_line(prefix: str, day: dict[str, Any]) -> str:
            parts = [f"📅 {prefix}"]
            desc = day_text(day)
            if desc:
                parts.append(desc)
            tmin = self._s(day.get("tempMin"))
            tmax = self._s(day.get("tempMax"))
            if tmin or tmax:
                parts.append(f"{tmin or '?'}~{tmax or '?'}℃")
            line = " ".join(parts)
            wind_day = self._wind_str(day.get("windDirDay"), day.get("windScaleDay"))
            if wind_day:
                line += f" · {wind_day}"
            return line

        labels: list[tuple[str, str]] = []
        for w in warnings:
            typ = self._s(w.get("typeName"))
            level = self._s(w.get("level"))
            if typ:
                base = typ.replace("预警", "") if "预警" in typ else typ
                label = f"{base}{level}预警" if level else f"{base}预警"
            else:
                label = self._s(w.get("title"), "气象预警")
                if len(label) > 26:
                    label = label[:25] + "…"
            labels.append((label, self._warning_time(w.get("endTime"))))

        now_parts: list[str] = ["🌡 现在"]
        desc_now = self._s(now.get("text"))
        temp = self._s(now.get("temp"))
        feels = self._s(now.get("feelsLike"))
        if desc_now:
            now_parts.append(desc_now)
        if temp:
            now_parts.append(f"{temp}℃")
        now_line = " ".join(now_parts)
        if feels:
            now_line += f"（体感 {feels}℃）"

        extra_now: list[str] = []
        wind_now = self._wind_str(now.get("windDir"), now.get("windScale"))
        if wind_now:
            extra_now.append(wind_now)
        humidity = self._s(now.get("humidity"))
        if humidity:
            extra_now.append(f"湿度 {humidity}%")
        vis = self._s(now.get("vis"))
        if vis:
            extra_now.append(f"能见度 {vis}km")

        air_line = self._air_line(air)

        idx_lines: list[str] = []
        if not compact:
            for keys, icon, label in (
                (("穿衣",), "👕", "穿衣"),
                (("感冒",), "🤧", "感冒"),
                (("洗车",), "🚗", "洗车"),
                (("空气污染扩散", "空气扩散"), "🪟", "空气扩散"),
            ):
                line = self._index_line(indices, keys, icon, label, with_tip=True)
                if line:
                    idx_lines.append(line)
        else:
            for keys, icon, label in (
                (("穿衣",), "👕", "穿衣"),
                (("感冒",), "🤧", "感冒"),
                (("洗车",), "🚗", "洗车"),
                (("空气污染扩散", "空气扩散"), "🪟", "空气扩散"),
            ):
                line = self._index_line(indices, keys, icon, label, with_tip=False)
                if line:
                    idx_lines.append(line)

        if compact:
            lines: list[str] = []
            if labels:
                more = f" 等 {len(labels)} 条" if len(labels) > 4 else ""
                lines.append("⚠️ " + "、".join(lb for lb, _ in labels[:4]) + more)
            lines.append(now_line + (" · " + " · ".join(extra_now) if extra_now else ""))
            if air_line:
                lines.append(air_line)
            if today:
                lines.append(day_line("今天", today))
            if tomorrow:
                lines.append(day_line("明天", tomorrow))
            if idx_lines:
                lines.append(" · ".join(idx_lines))
            return "\n".join(lines)

        sections: list[str] = []
        if labels:
            warn_lines = ["⚠️ 气象预警"]
            for label, end in labels[:4]:
                warn_lines.append(f"· {label}" + (f"（至 {end}）" if end else ""))
            if len(labels) > 4:
                warn_lines.append(f"· 另有 {len(labels) - 4} 条预警")
            sections.append("\n".join(warn_lines))

        cur_lines = [now_line]
        if extra_now:
            cur_lines.append("🌬 " + " · ".join(extra_now))
        if air_line:
            cur_lines.append(air_line)
        if today:
            cur_lines.append(day_line("今天", today))
            sun_parts: list[str] = []
            sunrise = self._clock(today.get("sunrise"))
            sunset = self._clock(today.get("sunset"))
            if sunrise and sunset:
                sun_parts.append(f"日出 {sunrise} / 日落 {sunset}")
            uv = self._uv_text(today.get("uvIndex"))
            if uv:
                sun_parts.append(f"紫外线 {uv}")
            if sun_parts:
                cur_lines.append("🌅 " + " · ".join(sun_parts))
        sections.append("\n".join(cur_lines))
        if idx_lines:
            sections.append("\n".join(idx_lines))
        if tomorrow:
            sections.append(day_line("明天", tomorrow))
        return "\n\n".join(sections)

    async def _build_weather_digest(self, header: str = "☀️ 天气早报") -> str:
        cities = self._weather_cities()
        if not cities:
            raise WeatherError("还没有配置天气城市")
        single = len(cities) == 1
        blocks: list[tuple[str, dict[str, Any]]] = []
        failed: list[str] = []
        for c in cities:
            try:
                bundle = await fetch_weather_bundle(
                    self._get_http(),
                    self.cfg.qweather_api_key,
                    c["id"],
                    c["name"],
                )
                blocks.append((c["name"], bundle))
            except Exception as exc:  # noqa: BLE001
                failed.append(f"{c['name']}（{exc}）")
        if failed:
            raise WeatherError("获取天气失败：" + "；".join(failed))
        stamp = self.now().strftime("%m-%d %H:%M")
        footer = f"🕘 {stamp} · 小云助手"
        if single:
            name, bundle = blocks[0]
            return format_card(f"{header} · {name}", self._weather_city_text(bundle), footer)
        body_parts: list[str] = []
        for name, bundle in blocks:
            body_parts.append(f"📍 {name}\n" + self._weather_city_text(bundle, compact=True))
        return format_card(header, "\n\n".join(body_parts), footer)

    async def send_weather_now(self, actor: str = "system") -> str:
        """立即向全员发送一次当前天气（手动触发）。"""
        if not self.cfg.weather_ready:
            raise WeatherError("未配置 QWEATHER_API_KEY，无法发送天气")
        text = await self._build_weather_digest("☀️ 天气速报")
        await self.app.send_text("@all", text)
        names = "、".join(c["name"] for c in self._weather_cities())
        self.store.add_log(actor, "weather_sent", f"手动发送 · {names}")
        log.info("手动天气推送已发送给全员（%s，by %s）", names, actor)
        return text

    async def process_weather(self) -> None:
        if not self.cfg.weather_ready:
            return
        if self.store.get_setting("weather_enabled", "0") != "1":
            return
        next_at = int(self.store.get_setting("weather_next_at", "0") or 0)
        if next_at <= 0:
            self._recalc_weather_next()
            return
        now_ts = int(time.time())
        if next_at > now_ts:
            return
        try:
            text = await self._build_weather_digest("☀️ 天气早报")
            await self.app.send_text("@all", text)
        except Exception as exc:  # noqa: BLE001
            log.warning("天气推送发送失败，10 分钟后重试：%s", exc)
            self.store.set_setting("weather_next_at", str(now_ts + 600))
            return
        names = "、".join(c["name"] for c in self._weather_cities())
        log.info("天气推送已发送给全员（%s）", names)
        self.store.add_log("system", "weather_sent", f"自动 · {names} · {self._fmt_local(now_ts)}")
        ts = self._recalc_weather_next()
        log.info("下一次天气推送：%s", self._fmt_local(ts))

    # ---------- 企业微信机器人回调 ----------

    async def on_authenticated(self) -> None:
        log.info("智能机器人长连接认证成功")
        self.touch_heartbeat()
        # 预热 token、通讯录，并同步 H5 账号
        if self.app.ready:
            try:
                await self.app.get_token()
                users = await self.app.list_users(force_refresh=True)
                await self._sync_h5_accounts(users)
            except Exception as exc:  # noqa: BLE001
                log.warning("自建应用凭据预热失败：%s", exc)

    async def _sync_h5_accounts(self, users: list[dict[str, Any]]) -> None:
        self.store.sync_h5_users(users, self.cfg.admin_userids)
        admins = [u for u in self.store.list_h5_users() if u["is_admin"] and not u["has_pin"]]
        if not admins:
            return
        if self.cfg.h5_admin_pin:
            pin_hash, pin_salt = hash_pin(self.cfg.h5_admin_pin)
            for u in admins:
                self.store.set_h5_pin(u["userid"], pin_hash, pin_salt)
                log.info("已为管理员 %s 设置 H5 初始登录码（来自 H5_ADMIN_PIN）", u["userid"])
        else:
            for u in admins:
                pin = gen_pin()
                pin_hash, pin_salt = hash_pin(pin)
                self.store.set_h5_pin(u["userid"], pin_hash, pin_salt)
                log.warning("管理员 %s 未配置 H5 登录码，已生成临时登录码：%s（请尽快登录修改或设置 H5_ADMIN_PIN）", u["userid"], pin)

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
            await self._reply(frame, f"你的 userid：{sender} {role}".rstrip())
            return

        if cmd in {"天气", "查天气", "天气怎么样", "今天天气"}:
            if not self.cfg.weather_ready:
                await self._reply(frame, "⚠️ 未配置和风天气 API Key。")
                return
            try:
                text = await self._build_weather_digest("☀️ 天气速报")
            except WeatherError as exc:
                await self._reply(frame, f"⚠️ {exc}")
                return
            await self._reply(frame, text)
            return

        if cmd.startswith(("提醒列表", "我的提醒", "列表")):
            await self._reply(frame, self._format_reminder_list(sender))
            return

        m = re.match(r"^(?:取消提醒|取消|删除提醒)\s*#?(\d+)\s*$", cmd)
        if m:
            rid = int(m.group(1))
            ok = self.store.cancel_reminder(rid, actor=sender, is_admin=self._is_admin(sender))
            if ok:
                self.store.add_log(sender, "reminder_cancel", f"#{rid}")
                await self._reply(frame, f"✅ 已取消提醒 #{rid}")
            else:
                await self._reply(frame, f"没找到可取消的提醒 #{rid}（只能取消自己创建的待提醒/已暂停项）。")
            return

        m = re.match(r"^(?:暂停提醒|暂停)\s*#?(\d+)\s*$", cmd)
        if m:
            ok, msg = self.pause_reminder(int(m.group(1)), sender, self._is_admin(sender))
            await self._reply(frame, ("✅ " if ok else "⚠️ ") + msg)
            return

        m = re.match(r"^(?:恢复提醒|恢复|继续提醒)\s*#?(\d+)\s*$", cmd)
        if m:
            ok, msg = self.resume_reminder(int(m.group(1)), sender, self._is_admin(sender))
            await self._reply(frame, ("✅ " if ok else "⚠️ ") + msg)
            return

        m = re.match(r"^稍后(?:再)?\s*(?:(?P<num>\d+)\s*(?P<unit>分钟|分|小时|钟头))?\s*$", cmd)
        if m:
            await self._snooze_last_sent(frame, sender, m.group("num"), m.group("unit"))
            return

        # 共享待办
        if cmd in {"待办列表", "待办清单", "我的待办", "待办"}:
            await self._reply(frame, await self._format_todo_list())
            return

        m = re.match(r"^(?:加待办|记待办|待办)\s+(?P<rest>.+)$", cmd)
        if m:
            await self._handle_add_todo(frame, sender, m.group("rest").strip())
            return

        m = re.match(r"^(?:完成|搞定|做完了?)\s*#?(\d+)\s*$", cmd)
        if m:
            tid = int(m.group(1))
            row = self.store.get_todo(tid)
            if not row:
                await self._reply(frame, f"没找到待办 #{tid}。")
                return
            if row["done"]:
                await self._reply(frame, f"待办 #{tid}「{row['title']}」已经完成啦～")
                return
            updated = self.store.toggle_todo(tid, sender)
            if updated:
                self.store.add_log(sender, "todo_done", f"#{tid} {row['title']}")
                await self._reply(frame, f"✅ 已完成待办 #{tid}：{row['title']}")
            else:
                await self._reply(frame, f"操作失败：没找到待办 #{tid}。")
            return

        m = re.match(r"^(?:删除待办)\s*#?(\d+)\s*$", cmd)
        if m:
            tid = int(m.group(1))
            row = self.store.get_todo(tid)
            if not row:
                await self._reply(frame, f"没找到待办 #{tid}。")
                return
            if self.store.delete_todo(tid, sender, self._is_admin(sender)):
                self.store.add_log(sender, "todo_delete", f"#{tid} {row['title']}")
                await self._reply(frame, f"🗑 已删除待办 #{tid}：{row['title']}")
            else:
                await self._reply(frame, "只能删除自己创建的待办（管理员可删任意）。")
            return

        # 立即发送给指定成员
        m = re.match(r"^(?:发消息给|发消息|发给|发|告诉)\s*(?P<rest>.+)$", cmd, re.S)
        if m:
            await self._handle_send_cmd(frame, sender, m.group("rest").strip())
            return

        # 全员通报：可立即，也可带时间定时
        m = re.match(r"^(?:通知|广播|通报|公告|全员)\s*(?P<rest>.+)$", cmd, re.S)
        if m:
            await self._handle_notice_cmd(frame, sender, chattype, chatid, m.group("rest").strip())
            return

        m = re.match(r"^(?:提醒我?|定时)\s*(?P<rest>.+)$", cmd, re.S)
        if m:
            await self._create_reminder(frame, sender, chattype, chatid, m.group("rest").strip())
            return

        # 自定义关键词应答（/data/faq.json）
        for keyword, reply in self._load_faq():
            if keyword.casefold() in cmd.casefold():
                await self._reply(frame, reply)
                return

        await self._reply(frame, "没看懂这条指令～发「帮助」查看用法，例如：\n• 提醒 张三 明天 9:00 交房租\n• 发 张三 今晚不回家吃饭")

    # ---------- 消息发送 / 通报 ----------

    async def send_immediate(self, sender_uid: str, target_userid: str, content: str) -> str:
        """立即发送：@all 走全员通报（需权限），其他成员单发。返回目标显示名。"""
        content = content.strip()
        if not content:
            raise ValueError("内容不能为空")
        sender_name = await self.user_name(sender_uid)
        stamp = self.now().strftime("%m-%d %H:%M")
        if target_userid == "@all":
            if not self._can_broadcast(sender_uid):
                raise PermissionError("你没有全员通报权限")
            text = format_card("📢 全员通报", content, f"👤 {sender_name} · 🕘 {stamp}")
            await self.app.send_text("@all", text)
            self.store.add_log(sender_uid, "broadcast", content[:200])
            return "全员"
        users = await self.app.list_users()
        target = next((u for u in users if u["userid"] == target_userid), None)
        if not target:
            raise ValueError("成员不存在")
        text = format_card(f"📨 {sender_name} 的消息", content, f"🕘 {stamp} · 小云助手")
        await self.app.send_text(target_userid, text)
        self.store.add_log(sender_uid, "send_immediate", f"给 {target['name']}：{content[:200]}")
        return str(target["name"])

    async def broadcast(self, sender_uid: str, content: str) -> None:
        """全员通报：机器人指令与 H5 共用。"""
        await self.send_immediate(sender_uid, "@all", content)

    async def _handle_send_cmd(self, frame: dict[str, Any], sender: str, rest: str) -> None:
        parts = rest.split(maxsplit=1)
        if len(parts) < 2:
            await self._reply(frame, "格式：发 张三 今晚不回家吃饭（也可以发 全员 内容）")
            return
        target_tok, content = parts[0], parts[1].strip()
        if not content:
            await self._reply(frame, "请写上要发送的内容。")
            return
        if target_tok.lstrip("@") in _ALL_TARGET_NAMES:
            target_uid, target_name = "@all", "全员"
        else:
            users = await self.app.list_users()
            try:
                target_uid, target_name = self._resolve_member(target_tok, users)
            except ParseError as exc:
                await self._reply(frame, f"⚠️ {exc}")
                return
        try:
            await self.send_immediate(sender, target_uid, content)
        except PermissionError as exc:
            await self._reply(frame, f"⚠️ {exc}（需要管理员在 ADMIN_USERIDS 中，或开启 ALLOW_ALL_BROADCAST）")
            return
        except Exception as exc:  # noqa: BLE001
            log.exception("立即发送失败")
            await self._reply(frame, f"❌ 发送失败：{exc}")
            return
        preview = content if len(content) <= 60 else content[:60] + "…"
        await self._reply(frame, f"✅ 已发送给 {target_name}：{preview}")

    async def _handle_notice_cmd(
        self, frame: dict[str, Any], sender: str, chattype: str, chatid: str, rest: str
    ) -> None:
        # 兼容「通知 全员 内容」写法
        first, _, tail = rest.partition(" ")
        if first.lstrip("@") in _ALL_TARGET_NAMES and tail.strip():
            rest = tail.strip()
        if not rest:
            await self._reply(frame, "请写上通报内容，例如：通知 明天上午停水，请提前储水")
            return
        parsed = parse_time_prefix(rest, self.now())
        if parsed is not None:
            if not parsed.rest:
                await self._reply(frame, "缺少通报内容，例如：通知 明天 9:00 停水")
                return
            if not self._can_broadcast(sender):
                await self._reply(frame, "⚠️ 你没有全员通报权限（需要管理员在 ADMIN_USERIDS 中配置，或开启 ALLOW_ALL_BROADCAST）。")
                return
            await self._schedule_reminder(
                frame, sender, chattype, chatid,
                target_uid="@all", target_name="全员",
                content=parsed.rest, due=parsed.due, repeat=parsed.repeat,
            )
            return
        if not self._can_broadcast(sender):
            await self._reply(frame, "⚠️ 你没有全员通报权限（需要管理员在 ADMIN_USERIDS 中配置，或开启 ALLOW_ALL_BROADCAST）。")
            return
        try:
            await self.broadcast(sender, rest)
        except Exception as exc:  # noqa: BLE001
            log.exception("全员通报发送失败")
            await self._reply(frame, f"❌ 全员通报发送失败：{exc}")
            return
        preview = rest if len(rest) <= 60 else rest[:60] + "…"
        await self._reply(frame, f"✅ 已向全员通报：{preview}")

    # ---------- 提醒 ----------

    def _resolve_member(self, token: str, users: list[dict[str, Any]]) -> tuple[str, str]:
        from .parser import resolve_user

        return resolve_user(token, users)

    async def _create_reminder(
        self, frame: dict[str, Any], sender: str, chattype: str, chatid: str, body_text: str
    ) -> None:
        users = await self.app.list_users()
        me = next((u for u in users if u["userid"] == sender), None)
        sender_name = me["name"] if me else sender
        if not any(u["userid"] == sender for u in users):
            users = [*users, {"userid": sender, "name": sender_name}]
        parsed: ReminderCommand = parse_reminder(body_text, sender, sender_name, users, self.now())
        if parsed.target_userid == "@all" and not self._can_broadcast(sender):
            await self._reply(frame, "⚠️ 你没有全员通报权限（需要管理员在 ADMIN_USERIDS 中配置，或开启 ALLOW_ALL_BROADCAST）。")
            return
        await self._schedule_reminder(
            frame, sender, chattype, chatid,
            target_uid=parsed.target_userid, target_name=parsed.target_name,
            content=parsed.content, due=parsed.due, repeat=parsed.repeat,
        )

    async def _schedule_reminder(
        self,
        frame: dict[str, Any],
        sender: str,
        chattype: str,
        chatid: str,
        *,
        target_uid: str,
        target_name: str,
        content: str,
        due: datetime,
        repeat: str | None,
    ) -> None:
        now = self.now()
        if due <= now + timedelta(seconds=1):
            await self._reply(frame, f"⚠️ 时间已经过去了：{due.strftime('%Y-%m-%d %H:%M')}，请重新设置。")
            return
        rid = self.store.add_reminder(
            creator=sender,
            target_userid=target_uid,
            target_name=target_name,
            content=content,
            due_at=int(due.timestamp()),
            repeat=repeat,
            chattype=chattype,
            chatid=chatid,
        )
        self.store.add_log(
            sender, "reminder_create",
            f"#{rid} → {target_name} @ {due.strftime('%m-%d %H:%M')}：{content[:120]}",
        )
        repeat_label = REPEAT_LABELS.get(repeat or "", "")
        repeat_note = f"（{repeat_label}重复）" if repeat_label else ""
        await self._reply(
            frame,
            f"✅ 已设置提醒 #{rid}{repeat_note}\n"
            f"• 时间：{due.strftime('%Y-%m-%d %H:%M')}（{self.cfg.tz}）\n"
            f"• 对象：{target_name}\n"
            f"• 内容：{content}",
        )

    def snooze_reminder(
        self, rid: int, actor: str, minutes: int, is_admin: bool = False
    ) -> tuple[bool, int | str]:
        """稍后提醒。周期提醒：原提醒顺延到下一周期 + 新增一次性副本；非周期：直接改时间。"""
        row = self.store.get_reminder(rid)
        if not row:
            return False, "没找到这条提醒"
        if not is_admin and row["creator"] != actor:
            return False, "只能操作自己创建的提醒"
        if row["status"] != "pending":
            return False, "只有待提醒中的提醒可以稍后"
        minutes = max(1, min(int(minutes), 24 * 60))
        now_ts = int(time.time())
        new_due = now_ts + minutes * 60
        if row.get("repeat"):
            due_dt = datetime.fromtimestamp(int(row["due_at"]), self.tz)
            nxt = next_due(due_dt, str(row["repeat"]))
            while int(nxt.timestamp()) <= now_ts:
                nxt = next_due(nxt, str(row["repeat"]))
            self.store.set_due(rid, int(nxt.timestamp()))
            new_id = self.store.add_reminder(
                creator=row["creator"],
                target_userid=row["target_userid"],
                target_name=row["target_name"],
                content=row["content"],
                due_at=new_due,
                repeat=None,
                chattype=row["chattype"],
                chatid=row["chatid"],
            )
            detail = f"#{rid} 稍后 {minutes} 分钟（一次性 #{new_id} @ {self._fmt_local(new_due)}，原周期下次 {self._fmt_local(int(nxt.timestamp()))}）"
        else:
            self.store.set_due(rid, new_due)
            new_id = rid
            detail = f"#{rid} 稍后 {minutes} 分钟 → {self._fmt_local(new_due)}"
        self.store.add_log(actor, "reminder_snooze", detail)
        return True, new_id

    def pause_reminder(self, rid: int, actor: str, is_admin: bool = False) -> tuple[bool, str]:
        row = self.store.get_reminder(rid)
        if not row:
            return False, f"没找到提醒 #{rid}"
        if not is_admin and row["creator"] != actor:
            return False, "只能操作自己创建的提醒"
        if not row.get("repeat"):
            return False, "只有重复提醒可以暂停"
        if row["status"] != "pending":
            return False, "这条提醒当前不是在待提醒状态"
        self.store.pause_reminder(rid)
        self.store.add_log(actor, "reminder_pause", f"#{rid} {row['content'][:100]}")
        return True, f"已暂停提醒 #{rid}（{row['content']}），发「恢复提醒 {rid}」可恢复"

    def resume_reminder(self, rid: int, actor: str, is_admin: bool = False) -> tuple[bool, str]:
        row = self.store.get_reminder(rid)
        if not row:
            return False, f"没找到提醒 #{rid}"
        if not is_admin and row["creator"] != actor:
            return False, "只能操作自己创建的提醒"
        if row["status"] != "paused":
            return False, "这条提醒没有在暂停中"
        due_dt = datetime.fromtimestamp(int(row["due_at"]), self.tz)
        now = self.now()
        guard = 0
        while due_dt <= now and guard < 1000:
            due_dt = next_due(due_dt, str(row.get("repeat") or "daily"))
            guard += 1
        self.store.resume_reminder(rid, int(due_dt.timestamp()))
        self.store.add_log(actor, "reminder_resume", f"#{rid} 下次 {due_dt.strftime('%m-%d %H:%M')}")
        return True, f"已恢复提醒 #{rid}，下次提醒：{due_dt.strftime('%Y-%m-%d %H:%M')}"

    async def _snooze_last_sent(
        self, frame: dict[str, Any], sender: str, num: str | None, unit: str | None
    ) -> None:
        minutes = 10
        if num:
            minutes = int(num) * (60 if (unit or "").startswith(("小时", "钟头")) else 1)
        minutes = max(1, min(minutes, 24 * 60))
        row = self.store.latest_sent_for_target(sender, int(time.time()) - 48 * 3600)
        if not row:
            await self._reply(frame, "最近 48 小时没有发给你的提醒可以稍后～")
            return
        due_at = int(time.time()) + minutes * 60
        new_id = self.store.add_reminder(
            creator=row["creator"],
            target_userid=row["target_userid"],
            target_name=row["target_name"],
            content=row["content"],
            due_at=due_at,
            repeat=None,
            chattype=row["chattype"],
            chatid=row["chatid"],
        )
        self.store.add_log(sender, "reminder_snooze", f"#{new_id} 稍后 {minutes} 分钟（原 #{row['id']}）")
        await self._reply(frame, f"✅ 好的，{minutes} 分钟后再提醒你一次：{row['content']}")

    async def _handle_add_todo(self, frame: dict[str, Any], sender: str, rest: str) -> None:
        users = await self.app.list_users()
        assignee_uid = ""
        assignee_name = ""
        title = rest.strip()
        tokens = rest.split(maxsplit=1)
        first = tokens[0]
        remainder = tokens[1].strip() if len(tokens) > 1 else ""
        if first in ("给", "指派") and remainder:
            tokens2 = remainder.split(maxsplit=1)
            first = tokens2[0]
            remainder = tokens2[1].strip() if len(tokens2) > 1 else ""
        candidate = first.lstrip("@")
        matched = next(
            (
                u for u in users
                if candidate == str(u.get("userid"))
                or candidate.casefold() == str(u.get("name", "")).casefold()
            ),
            None,
        )
        if matched and remainder:
            assignee_uid = str(matched["userid"])
            assignee_name = str(matched.get("name") or assignee_uid)
            title = remainder
        if not title:
            await self._reply(frame, "请写待办内容，例如：待办 买菜；待办 张三 交房租")
            return
        tid = self.store.add_todo(
            creator=sender,
            title=title,
            assignee_userid=assignee_uid,
            assignee_name=assignee_name,
        )
        self.store.add_log(sender, "todo_add", f"#{tid} {title}" + (f" → {assignee_name}" if assignee_name else ""))
        suffix = f"（指派给 {assignee_name}）" if assignee_name else "（全家共享）"
        await self._reply(frame, f"✅ 已添加待办 #{tid}：{title} {suffix}")

    async def _format_todo_list(self) -> str:
        rows = self.store.list_todos(include_done=False)
        if not rows:
            return "📭 没有未完成的待办。\n发「待办 买菜」可以添加一条。"
        lines = ["📝 未完成待办", RULE]
        for r in rows[:30]:
            who = f" → {r['assignee_name']}" if r["assignee_name"] else ""
            when = f"{r['due_date']} {r.get('remind_time') or ''}".strip()
            due = f"（{when}）" if when else ""
            lines.append(f"#{r['id']}  {r['title']}{who}{due}")
        lines.append("")
        lines.append("发「完成 编号」可标记完成")
        return "\n".join(lines)

    def _format_reminder_list(self, sender: str) -> str:
        show_all = self._is_admin(sender) and bool(self.cfg.admin_userids)
        rows = self.store.list_active(None if show_all else sender, limit=40)
        if not rows:
            return "📭 目前没有待提醒的事项。"
        lines = ["📋 待提醒事项", RULE]
        for r in rows:
            repeat = f"（{REPEAT_LABELS.get(r['repeat'] or '', '')}）" if r["repeat"] in REPEAT_LABELS else ""
            paused = "⏸ 已暂停 · " if r["status"] == "paused" else ""
            who = f"[{r['creator']}] " if show_all and r["creator"] != sender else ""
            when = ("下次 " if r["status"] == "paused" else "") + self._fmt_local(r["due_at"])
            lines.append(f"#{r['id']}  {paused}{when} → {r['target_name']}：{r['content']}{repeat} {who}".rstrip())
        return "\n".join(lines)

    # ---------- 定时调度 ----------

    async def scheduler_loop(self, stop: asyncio.Event) -> None:
        log.info("提醒调度器已启动")
        while not stop.is_set():
            try:
                await self.process_due()
            except Exception:  # noqa: BLE001
                log.exception("处理到期提醒失败")
            try:
                await self.process_followups()
            except Exception:  # noqa: BLE001
                log.exception("处理回执催办失败")
            try:
                await self.process_weather()
            except Exception:  # noqa: BLE001
                log.exception("处理天气早报失败")
            try:
                await self.process_anniversaries()
            except Exception:  # noqa: BLE001
                log.exception("处理纪念日提醒失败")
            try:
                await self.process_todos()
            except Exception:  # noqa: BLE001
                log.exception("处理待办提醒失败")
            self.touch_heartbeat()
            try:
                await asyncio.wait_for(stop.wait(), timeout=5)
            except asyncio.TimeoutError:
                pass
        log.info("提醒调度器已停止")

    def _confirm_link(self, row: dict[str, Any]) -> str:
        if not self.cfg.h5_base_url:
            return ""
        token = str(row.get("confirm_token") or "")
        # 历史版本待发送提醒存的是 16 位长码，发送前换成 5 位短码；已发出的旧链接保持有效
        if token and len(token) > 8 and row.get("status") == "pending":
            token = ""
        if not token:
            import secrets

            alphabet = "23456789abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ"
            token = ""
            for _ in range(30):
                candidate = "".join(secrets.choice(alphabet) for _ in range(5))
                if not self.store.get_by_confirm_token(candidate):
                    token = candidate
                    break
            if not token:
                token = secrets.token_urlsafe(8)[:8]
            self.store.set_confirm_token(int(row["id"]), token)
            row["confirm_token"] = token
        return f"{self.cfg.h5_base_url}/c/{token}"

    async def process_due(self) -> None:
        now_ts = int(time.time())
        for row in self.store.due_reminders(now_ts):
            rid = int(row["id"])
            due_dt = datetime.fromtimestamp(int(row["due_at"]), self.tz)
            creator_name = await self.user_name(row["creator"])
            due_text = due_dt.strftime("%m-%d %H:%M")
            is_all = row["target_userid"] == "@all"
            title = "📢 定时通报" if is_all else "⏰ 定时提醒"
            meta = f"👤 来自 {creator_name} · 原定 {due_text}"
            content = format_card(title, row["content"], meta)
            if not is_all:
                link = self._confirm_link(row)
                if link:
                    content = "\n".join(
                        [
                            title,
                            RULE,
                            row["content"],
                            "",
                            meta,
                            RULE,
                            "✅ 完成后请点下方链接确认",
                            link,
                        ]
                    )
            try:
                await self.app.send_text(row["target_userid"], content)
            except Exception as exc:  # noqa: BLE001
                retries = int(row["retries"]) + 1
                self.store.mark_retry(rid, retries, now_ts + 60 * retries)
                log.warning("提醒 #%s 发送失败（第 %s 次）：%s", rid, retries, exc)
                continue

            self.store.mark_sent(rid)
            self.store.add_log("system", "reminder_sent", f"#{rid} → {row['target_name']}：{row['content'][:120]}")
            log.info("提醒 #%s 已发送给 %s（%s）", rid, row["target_name"], row["target_userid"])

            if row["repeat"]:
                nxt = next_due(due_dt, str(row["repeat"]))
                self.store.add_reminder(
                    creator=row["creator"],
                    target_userid=row["target_userid"],
                    target_name=row["target_name"],
                    content=row["content"],
                    due_at=int(nxt.timestamp()),
                    repeat=row["repeat"],
                    chattype=row["chattype"],
                    chatid=row["chatid"],
                )

            if self.cfg.notify_creator and row["creator"] != row["target_userid"]:
                try:
                    notice = format_card(
                        "✅ 提醒已送达",
                        f"收件人：{row['target_name']}\n事项：{row['content']}\n原定：{due_text}",
                    )
                    await self.app.send_text(row["creator"], notice)
                except Exception as exc:  # noqa: BLE001
                    log.warning("通知创建者失败：%s", exc)

    async def process_followups(self) -> None:
        now_ts = int(time.time())
        nag_before = now_ts - max(1, self.cfg.confirm_nag_minutes) * 60
        for row in self.store.unconfirmed_for_nag(nag_before):
            rid = int(row["id"])
            link = self._confirm_link(row)
            if link:
                text = "\n".join(
                    ["⏰ 提醒还没确认", RULE, row["content"], "", "✅ 完成后请点下方链接确认", link]
                )
            else:
                text = format_card("⏰ 提醒还没确认", row["content"], "发「稍后 10分钟」可再次提醒")
            try:
                await self.app.send_text(row["target_userid"], text)
                self.store.mark_nagged(rid, now_ts)
                log.info("提醒 #%s 已催办（%s 未确认）", rid, row["target_name"])
            except Exception as exc:  # noqa: BLE001
                self.store.mark_nagged(rid, now_ts)
                log.warning("催办提醒 #%s 失败：%s", rid, exc)

        esc_before = now_ts - max(1, self.cfg.confirm_escalate_minutes) * 60
        for row in self.store.unconfirmed_for_escalate(esc_before):
            rid = int(row["id"])
            try:
                body = (
                    f"你给 {row['target_name']} 的提醒「{row['content']}」\n"
                    f"已超过 {self.cfg.confirm_escalate_minutes} 分钟仍未确认"
                )
                await self.app.send_text(
                    row["creator"],
                    format_card("⚠️ 提醒未确认", body, f"🕘 {self.now().strftime('%m-%d %H:%M')} · 小云助手"),
                )
                self.store.mark_escalated(rid, now_ts)
                self.store.add_log("system", "reminder_escalated", f"#{rid} → 通知创建者 {row['creator']}")
                log.info("提醒 #%s 未确认，已通知创建者 %s", rid, row["creator"])
            except Exception as exc:  # noqa: BLE001
                self.store.mark_escalated(rid, now_ts)
                log.warning("通知创建者失败 #%s：%s", rid, exc)

    async def process_anniversaries(self) -> None:
        """纪念日当天按各自设置的推送时间只向创建者本人发送一次提醒。"""
        now = self.now()
        today = now.date()
        today_s = today.isoformat()
        hm = now.strftime("%H:%M")
        now_ts = int(now.timestamp())
        for row in self.store.list_anniversaries():
            if not row.get("remind_enabled", 1):
                continue
            payload = anniversary_payload(row, today)
            if not payload or not payload["is_today"]:
                continue
            remind_time = str(row.get("remind_time") or "09:00")
            if hm < remind_time:
                continue
            if str(row.get("last_notified") or "") == today_s:
                continue
            aid = int(row["id"])
            creator = str(row.get("creator") or "").strip()
            if not creator:
                log.warning("纪念日 #%s 没有创建者，跳过推送", aid)
                continue
            if self._anniv_retry.get(aid, 0) > now_ts:
                continue
            try:
                text = anniversary_message(row, today)
                await self.app.send_text(creator, text)
            except Exception as exc:  # noqa: BLE001
                self._anniv_retry[aid] = now_ts + 600
                log.warning("纪念日 #%s 推送失败，10 分钟后重试：%s", aid, exc)
                continue
            self._anniv_retry.pop(aid, None)
            self.store.mark_anniversary_notified(aid, today_s)
            self.store.add_log("system", "anniversary_sent", f"#{aid} {row['title']} · {today_s} · 仅推送创建者")
            log.info("纪念日 #%s「%s」已推送给 %s（%s）", aid, row["title"], creator, today_s)

    async def process_todos(self) -> None:
        """待办到点提醒：有指派推给被指派人并抄送创建者；未指派推给创建者。"""
        now = self.now()
        now_ts = int(now.timestamp())
        for row in self.store.list_todos(include_done=False):
            if row.get("done"):
                continue
            due_date = str(row.get("due_date") or "").strip()
            remind_time = str(row.get("remind_time") or "").strip()
            if not due_date or not remind_time:
                continue
            try:
                due_dt = datetime.strptime(f"{due_date} {remind_time}", "%Y-%m-%d %H:%M").replace(tzinfo=self.tz)
            except ValueError:
                continue
            if due_dt > now:
                continue
            # 超过 12 小时不再补推，避免重启后打扰过期待办
            if now - due_dt > timedelta(hours=12):
                continue
            key = f"{due_date} {remind_time}"
            if str(row.get("last_notified") or "") == key:
                continue
            tid = int(row["id"])
            if self._todo_retry.get(tid, 0) > now_ts:
                continue
            creator = str(row.get("creator") or "").strip()
            assignee_uid = str(row.get("assignee_userid") or "").strip()
            target = assignee_uid or creator
            if not target:
                log.warning("待办 #%s 没有创建者/指派人，跳过提醒", tid)
                continue
            assignee_name = str(row.get("assignee_name") or "").strip()
            lines = [row["title"], f"📅 {due_date} {remind_time}"]
            if assignee_name:
                lines.append(f"👤 指派给：{assignee_name}")
            lines.append("完成后记得在待办里勾选掉～")
            text = format_card(
                "📝 待办提醒",
                "\n".join(lines),
                f"🕘 {now.strftime('%m-%d %H:%M')} · 小云助手",
            )
            sent_primary = False
            try:
                await self.app.send_text(target, text)
                sent_primary = True
                if assignee_uid and creator and creator != assignee_uid:
                    copy_text = format_card(
                        "📝 待办已提醒",
                        f"已提醒 {assignee_name or '对方'}：{row['title']}\n📅 {due_date} {remind_time}",
                        f"🕘 {now.strftime('%m-%d %H:%M')} · 小云助手",
                    )
                    await self.app.send_text(creator, copy_text)
            except Exception as exc:  # noqa: BLE001
                if not sent_primary:
                    self._todo_retry[tid] = now_ts + 600
                    log.warning("待办 #%s 提醒失败，10 分钟后重试：%s", tid, exc)
                    continue
                log.warning("待办 #%s 已提醒 %s，但抄送创建者失败：%s", tid, target, exc)
            self._todo_retry.pop(tid, None)
            self.store.mark_todo_notified(tid, key)
            self.store.add_log("system", "todo_sent", f"#{tid} {row['title']} · {key}")
            log.info("待办 #%s「%s」已提醒 %s（%s）", tid, row["title"], target, key)