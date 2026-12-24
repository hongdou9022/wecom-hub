"""纪念日：公历 / 农历换算、下次到来时间与文案格式化。"""

from __future__ import annotations

from datetime import date
from typing import Any

from lunardate import LunarDate

KIND_LABELS = {"anniversary": "纪念日", "birthday": "生日", "other": "其他"}

_LUNAR_MONTHS = ["正月", "二月", "三月", "四月", "五月", "六月", "七月", "八月", "九月", "十月", "冬月", "腊月"]
_LUNAR_DAYS = [
    "初一", "初二", "初三", "初四", "初五", "初六", "初七", "初八", "初九", "初十",
    "十一", "十二", "十三", "十四", "十五", "十六", "十七", "十八", "十九", "二十",
    "廿一", "廿二", "廿三", "廿四", "廿五", "廿六", "廿七", "廿八", "廿九", "三十",
]


def lunar_md_text(month: int, day: int, is_leap: bool = False) -> str:
    m = _LUNAR_MONTHS[month - 1] if 1 <= month <= 12 else f"{month}月"
    d = _LUNAR_DAYS[day - 1] if 1 <= day <= 30 else f"{day}日"
    return ("闰" if is_leap else "") + m + d


def solar_to_lunar(solar: date) -> dict[str, Any] | None:
    """公历 → 农历；超出支持范围返回 None。"""
    try:
        ld = LunarDate.from_solar_date(solar.year, solar.month, solar.day)
        leap = bool(ld.is_leap_month)
        return {
            "year": int(ld.year),
            "month": int(ld.month),
            "day": int(ld.day),
            "is_leap": leap,
            "text": "农历" + lunar_md_text(int(ld.month), int(ld.day), leap),
        }
    except Exception:  # noqa: BLE001
        return None


def lunar_to_solar_strict(year: int, month: int, day: int, is_leap: bool = False) -> date | None:
    """严格校验农历日期（闰月必须真实存在、日期必须合法）。"""
    try:
        return LunarDate(year, month, day, bool(is_leap)).to_solar_date()
    except Exception:  # noqa: BLE001
        return None


def lunar_to_solar(year: int, month: int, day: int, is_leap: bool = False) -> date | None:
    """农历 → 公历；闰月不存在则退回平月，三十不存在退回廿九。"""
    attempts = [(is_leap, day), (False, day)]
    if day == 30:
        attempts.append((is_leap, 29))
        attempts.append((False, 29))
    seen: set[tuple[bool, int]] = set()
    for leap, d in attempts:
        key = (bool(leap), d)
        if key in seen:
            continue
        seen.add(key)
        try:
            return LunarDate(year, month, d, bool(leap)).to_solar_date()
        except Exception:  # noqa: BLE001
            continue
    return None


def _safe_date(year: int, month: int, day: int) -> date:
    try:
        return date(year, month, day)
    except ValueError:  # 2 月 29 日在平年按 2 月 28 日
        return date(year, 2, 28)


def anniversary_info(row: dict[str, Any]) -> dict[str, Any]:
    """读取纪念日的农历/公历元数据。"""
    calendar_type = row.get("calendar_type") or "solar"
    try:
        orig = date.fromisoformat(str(row.get("date", "")))
    except ValueError:
        orig = date.today()
    lunar_year = row.get("lunar_year")
    lunar_month = row.get("lunar_month")
    lunar_day = row.get("lunar_day")
    is_leap = bool(row.get("is_leap") or 0)
    lunar_text = ""
    if calendar_type == "lunar" and lunar_month and lunar_day:
        lunar_text = "农历" + lunar_md_text(int(lunar_month), int(lunar_day), is_leap)
    elif calendar_type == "lunar":
        info = solar_to_lunar(orig)
        if info:
            lunar_year, lunar_month, lunar_day = info["year"], info["month"], info["day"]
            is_leap = info["is_leap"]
            lunar_text = info["text"]
        else:
            calendar_type = "solar"
    return {
        "orig": orig,
        "calendar_type": calendar_type,
        "lunar_year": int(lunar_year) if lunar_year else None,
        "lunar_month": int(lunar_month) if lunar_month else None,
        "lunar_day": int(lunar_day) if lunar_day else None,
        "is_leap": is_leap,
        "lunar_text": lunar_text,
    }


def anniversary_occurrence(row: dict[str, Any], today: date) -> tuple[date, int]:
    """返回 (下一次到来公历日期, 第几周年/岁)。当天即返回今天。"""
    info = anniversary_info(row)
    orig = info["orig"]
    if info["calendar_type"] == "lunar" and info["lunar_month"] and info["lunar_day"]:
        lm, ld, leap = info["lunar_month"], info["lunar_day"], info["is_leap"]
        cur = solar_to_lunar(today)
        base_year = cur["year"] if cur else today.year
        orig_lunar_year = info["lunar_year"]
        if not orig_lunar_year:
            oi = solar_to_lunar(orig)
            orig_lunar_year = oi["year"] if oi else orig.year
        for y in (base_year, base_year + 1, base_year + 2):
            cand = lunar_to_solar(y, lm, ld, leap)
            if cand and cand >= today:
                years = max(0, y - orig_lunar_year) if orig_lunar_year else 0
                return cand, years
        # 理论上不可达，兜底按明年今天
        return _safe_date(today.year + 1, today.month, today.day), 0

    cand = _safe_date(today.year, orig.month, orig.day)
    if cand < today:
        cand = _safe_date(today.year + 1, orig.month, orig.day)
    return cand, max(0, cand.year - orig.year)


def anniversary_payload(row: dict[str, Any], today: date, name_map: dict[str, str] | None = None) -> dict[str, Any] | None:
    info = anniversary_info(row)
    occ, years = anniversary_occurrence(row, today)
    days = (occ - today).days
    kind = row.get("kind") if row.get("kind") in KIND_LABELS else "anniversary"
    if kind == "birthday":
        occasion = f"{years} 岁生日" if years > 0 else "生日"
    elif kind == "anniversary":
        occasion = f"{years} 周年" if years > 0 else "纪念日"
    else:
        occasion = f"{years} 周年" if years > 0 else ""
    when = occasion
    if days == 0:
        when = ("今天 · " + occasion) if occasion else "就是今天"
    name_map = name_map or {}
    creator = str(row.get("creator") or "")
    is_today = days == 0
    return {
        "id": int(row["id"]),
        "title": row["title"],
        "date": row["date"],
        "kind": kind,
        "kind_label": KIND_LABELS[kind],
        "note": row.get("note", ""),
        "calendar_type": info["calendar_type"],
        "lunar_text": info["lunar_text"],
        "lunar_year": info["lunar_year"],
        "lunar_month": info["lunar_month"],
        "lunar_day": info["lunar_day"],
        "is_leap": info["is_leap"],
        "remind_time": row.get("remind_time") or "09:00",
        "remind_enabled": bool(row.get("remind_enabled", 1)),
        "creator": creator,
        "creator_name": name_map.get(creator, creator),
        "days_until": days,
        "next_date": occ.isoformat(),
        "years": years,
        "is_today": is_today,
        "occasion_text": occasion,
        "when_text": when,
    }


def anniversary_message(row: dict[str, Any], today: date) -> str:
    payload = anniversary_payload(row, today)
    if not payload:
        return ""
    lines = ["🎂 纪念日提醒", "━━━━━━━━━━━━━━", f"今天是「{row['title']}」"]
    date_line = f"📅 {payload['next_date']}"
    if payload["lunar_text"]:
        date_line += f" · {payload['lunar_text']}"
    lines.append(date_line)
    if payload["occasion_text"]:
        icon = "🎈" if payload["kind"] == "birthday" else "✨"
        lines.append(f"{icon} {payload['occasion_text']}")
    if payload.get("note"):
        lines.append(f"💬 {row['note']}")
    lines.extend(["━━━━━━━━━━━━━━", "—— 小云助手"])
    return "\n".join(lines)