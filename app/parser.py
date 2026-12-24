"""自然语言提醒指令解析：提醒 张三 明天 9:00 交房租。"""

from __future__ import annotations

import re
from dataclasses import dataclass
from datetime import date, datetime, time, timedelta


class ParseError(ValueError):
    """指令格式无法解析。"""


_REPEAT_PREFIXES: tuple[tuple[str, str], ...] = (
    ("每天", "daily"),
    ("每周", "weekly"),
    ("每月", "monthly"),
    ("工作日", "workdays"),
)
_ALL_TARGET_NAMES = {"所有人", "全员", "大家", "全体", "全部"}


@dataclass
class ParsedTime:
    due: datetime
    repeat: str | None
    rest: str


@dataclass
class ReminderCommand:
    target_userid: str
    target_name: str
    due: datetime
    repeat: str | None
    content: str


_REL_RE = re.compile(
    r"^(?:(?P<num>\d+)\s*(?P<unit>秒钟?|分钟?|小时|钟头|天)|半\s*小时)\s*后\s*"
)
_DATE_FULL_RE = re.compile(
    r"^(?P<y>\d{4})\s*[-/年]\s*(?P<m>\d{1,2})\s*[-/月]\s*(?P<d>\d{1,2})\s*[日号]?\s*"
)
_DATE_MD_RE = re.compile(r"^(?P<m>\d{1,2})\s*月\s*(?P<d>\d{1,2})\s*[日号]?\s*")
_DAY_WORD_RE = re.compile(r"^(?P<word>今天|明天|后天)\s*")
_CLOCK_RE = re.compile(
    r"^(?P<mod>上午|早上|凌晨|中午|下午|晚上)?\s*"
    r"(?P<h>\d{1,2})\s*(?:[:：]|点|时)\s*(?P<mi>\d{1,2})?\s*分?"
)
_LEADING_MENTION_RE = re.compile(r"^@\S+\s+")
_SPACE_RE = re.compile(r"\s+")


def strip_leading_mentions(text: str) -> str:
    """去掉群聊消息开头 @ 机器人的部分。"""
    return _LEADING_MENTION_RE.sub("", text.strip(), count=1).strip()


def _apply_mod(hour: int, mod: str | None) -> int:
    if mod in ("下午", "晚上") and hour < 12:
        hour += 12
    elif mod == "中午" and hour < 11:
        hour += 12
    elif mod in ("上午", "早上", "凌晨") and hour == 12:
        hour = 0
    return hour


def _match_clock(text: str) -> tuple[int, int, int] | None:
    """匹配 HH:MM / H点M分，返回 (hour, minute, consumed)。"""
    m = _CLOCK_RE.match(text)
    if not m:
        return None
    hour = _apply_mod(int(m.group("h")), m.group("mod"))
    minute = int(m.group("mi")) if m.group("mi") is not None else 0
    if not (0 <= hour <= 23 and 0 <= minute <= 59):
        return None
    return hour, minute, m.end()


def parse_time_prefix(text: str, now: datetime) -> ParsedTime | None:
    """从文本开头解析时间，返回 ParsedTime（含剩余文本）或 None。"""
    s = text.strip()
    if not s:
        return None

    # 重复提醒前缀：每天 / 每周 / 每月 / 工作日 + HH:MM
    for prefix, repeat in _REPEAT_PREFIXES:
        if s.startswith(prefix):
            tail = s[len(prefix):].lstrip()
            clock = _match_clock(tail)
            if not clock:
                continue
            hour, minute, consumed = clock
            due = now.replace(hour=hour, minute=minute, second=0, microsecond=0)
            if due <= now:
                due += timedelta(days=1)
            if repeat == "workdays":
                while due.weekday() >= 5:  # 周六/周日顺延到周一
                    due += timedelta(days=1)
            rest = tail[consumed:].strip()
            return ParsedTime(due=due, repeat=repeat, rest=rest)

    # 相对时间：10分钟后 / 2小时后 / 半小时后
    m = _REL_RE.match(s)
    if m:
        if m.group("num") is not None:
            num = int(m.group("num"))
            unit = m.group("unit")
            if unit.startswith("秒"):
                delta = timedelta(seconds=num)
            elif unit.startswith("分"):
                delta = timedelta(minutes=num)
            elif unit.startswith("小时") or unit == "钟头":
                delta = timedelta(hours=num)
            else:
                delta = timedelta(days=num)
        else:
            delta = timedelta(minutes=30)
        return ParsedTime(due=now + delta, repeat=None, rest=s[m.end():].strip())

    # YYYY-MM-DD HH:MM
    m = _DATE_FULL_RE.match(s)
    if m:
        try:
            day = date(int(m.group("y")), int(m.group("m")), int(m.group("d")))
        except ValueError:
            return None
        clock = _match_clock(s[m.end():])
        if not clock:
            return None
        hour, minute, consumed = clock
        due = datetime.combine(day, time(hour, minute), tzinfo=now.tzinfo)
        rest = s[m.end():][consumed:].strip()
        return ParsedTime(due=due, repeat=None, rest=rest)

    # M月D日 HH:MM（没写年份：默认今年，已过则明年）
    m = _DATE_MD_RE.match(s)
    if m:
        clock = _match_clock(s[m.end():])
        if not clock:
            return None
        hour, minute, consumed = clock
        month, day_num = int(m.group("m")), int(m.group("d"))
        try:
            due = datetime(now.year, month, day_num, hour, minute, tzinfo=now.tzinfo)
        except ValueError:
            return None
        if due <= now:
            try:
                due = due.replace(year=now.year + 1)
            except ValueError:
                return None
        rest = s[m.end():][consumed:].strip()
        return ParsedTime(due=due, repeat=None, rest=rest)

    # 今天/明天/后天 HH:MM
    m = _DAY_WORD_RE.match(s)
    if m:
        clock = _match_clock(s[m.end():])
        if not clock:
            return None
        hour, minute, consumed = clock
        offset = {"今天": 0, "明天": 1, "后天": 2}[m.group("word")]
        base = now.date() + timedelta(days=offset)
        due = datetime.combine(base, time(hour, minute), tzinfo=now.tzinfo)
        rest = s[m.end():][consumed:].strip()
        return ParsedTime(due=due, repeat=None, rest=rest)

    # 只有时间：HH:MM / H点（今天已过则明天）
    clock = _match_clock(s)
    if clock:
        hour, minute, consumed = clock
        due = now.replace(hour=hour, minute=minute, second=0, microsecond=0)
        if due <= now:
            due += timedelta(days=1)
        return ParsedTime(due=due, repeat=None, rest=s[consumed:].strip())

    return None


def resolve_user(token: str, users: list[dict]) -> tuple[str, str]:
    """按姓名或 userid 精确匹配成员，返回 (userid, name)。"""
    key = token.strip().lstrip("@").strip()
    if not key:
        raise ParseError("缺少提醒对象。")
    matches: list[tuple[str, str]] = []
    for user in users:
        userid = str(user.get("userid", ""))
        name = str(user.get("name", "") or userid)
        if key == userid or key.casefold() == name.casefold():
            matches.append((userid, name))
    if not matches:
        known = "、".join(str(u.get("name") or u.get("userid")) for u in users[:30])
        hint = f" 目前可选：{known}" if known else ""
        raise ParseError(f"找不到成员「{key}」。{hint}")
    if len(matches) > 1:
        raise ParseError(f"「{key}」匹配到多个成员，请改用 userid 指定。")
    return matches[0]


def parse_reminder(
    text: str,
    sender_userid: str,
    sender_name: str,
    users: list[dict],
    now: datetime,
) -> ReminderCommand:
    """解析提醒指令。

    支持：
      提醒 张三 明天 9:00 交房租
      提醒 张三 10分钟后 喝水
      提醒 张三 每天 8:00 吃药
      提醒 明天 9:00 交房租        （不写对象 = 提醒自己）
      提醒 我 明天 9:00 开会
    """
    body = text.strip()
    first_match = _SPACE_RE.split(body, maxsplit=1)
    first = first_match[0]
    remainder = first_match[1].strip() if len(first_match) > 1 else ""

    target_userid: str | None = None
    target_name: str | None = None
    time_text = body

    if first in ("我", "自己", "我本人"):
        target_userid, target_name = sender_userid, sender_name
        time_text = remainder
    elif first.lstrip("@") in _ALL_TARGET_NAMES:
        target_userid, target_name = "@all", "全员"
        time_text = remainder
    elif first.startswith("@") or any(
        first == str(u.get("userid")) or first.casefold() == str(u.get("name", "")).casefold()
        for u in users
    ):
        target_userid, target_name = resolve_user(first, users)
        time_text = remainder

    parsed = parse_time_prefix(time_text, now)
    if parsed is not None:
        target_userid = target_userid or sender_userid
        target_name = target_name or sender_name
        if not parsed.rest:
            raise ParseError("缺少提醒内容，例如：提醒 张三 明天 9:00 交房租")
        return ReminderCommand(
            target_userid=target_userid,
            target_name=target_name,
            due=parsed.due,
            repeat=parsed.repeat,
            content=parsed.rest,
        )

    # 没识别到时间：如果第一个词后面跟着合法时间，说明是成员名写错了
    if target_userid is not None and target_userid != sender_userid:
        raise ParseError(
            "没识别到时间。支持：明天 9:00 / 今天 18:30 / 12月25日 09:00 / 10分钟后 / 每天 8:00"
        )
    if target_userid is None and remainder and parse_time_prefix(remainder, now) is not None:
        known = "、".join(str(u.get("name") or u.get("userid")) for u in users[:30])
        hint = f" 目前可选：{known}" if known else ""
        raise ParseError(f"找不到成员「{first.lstrip('@')}」。{hint}")
    raise ParseError(
        "没看懂这条提醒。格式：提醒 张三 明天 9:00 交房租；发「帮助」查看完整用法。"
    )