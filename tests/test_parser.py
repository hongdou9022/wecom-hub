from datetime import datetime
from zoneinfo import ZoneInfo

import pytest

from app.parser import ParseError, parse_reminder, parse_time_prefix, strip_leading_mentions

TZ = ZoneInfo("Asia/Shanghai")
NOW = datetime(2026, 12, 24, 15, 0, tzinfo=TZ)

USERS = [
    {"userid": "zhangsan", "name": "张三"},
    {"userid": "lisi", "name": "李四"},
    {"userid": "wangwu", "name": "王五"},
]


def test_strip_leading_mentions():
    assert strip_leading_mentions("@小云助手 提醒 张三 明天 9:00 交房租") == "提醒 张三 明天 9:00 交房租"
    assert strip_leading_mentions("提醒 张三 明天 9:00 交房租") == "提醒 张三 明天 9:00 交房租"
    assert strip_leading_mentions("@小云助手 @张三 你好") == "@张三 你好"


def test_time_tomorrow_clock():
    p = parse_time_prefix("明天 9:00 交房租", NOW)
    assert p is not None
    assert p.due == datetime(2026, 12, 25, 9, 0, tzinfo=TZ)
    assert p.rest == "交房租"
    assert p.repeat is None


def test_time_today_clock():
    p = parse_time_prefix("今天 18:30 吃饭", NOW)
    assert p.due == datetime(2026, 12, 24, 18, 30, tzinfo=TZ)
    assert p.rest == "吃饭"


def test_time_bare_clock_rolls_to_tomorrow():
    p = parse_time_prefix("9:00 开会", NOW)
    assert p.due == datetime(2026, 12, 25, 9, 0, tzinfo=TZ)


def test_time_bare_clock_future_today():
    p = parse_time_prefix("20点 开会", NOW)
    assert p.due == datetime(2026, 12, 24, 20, 0, tzinfo=TZ)
    assert p.rest == "开会"


def test_time_pm_modifier():
    p = parse_time_prefix("明天 晚上8点 看电影", NOW)
    assert p.due == datetime(2026, 12, 25, 20, 0, tzinfo=TZ)
    assert p.rest == "看电影"


def test_time_full_date():
    p = parse_time_prefix("2026-12-31 23:30 跨年", NOW)
    assert p.due == datetime(2026, 12, 31, 23, 30, tzinfo=TZ)
    assert p.rest == "跨年"


def test_time_month_day_this_year():
    p = parse_time_prefix("12月25日 09:00 开会", NOW)
    assert p.due == datetime(2026, 12, 25, 9, 0, tzinfo=TZ)


def test_time_month_day_next_year_when_passed():
    p = parse_time_prefix("1月1日 08:00 元旦", NOW)
    assert p.due == datetime(2027, 1, 1, 8, 0, tzinfo=TZ)


def test_time_relative_minutes():
    p = parse_time_prefix("10分钟后 喝水", NOW)
    assert p.due == datetime(2026, 12, 24, 15, 10, tzinfo=TZ)
    assert p.rest == "喝水"


def test_time_relative_hours():
    p = parse_time_prefix("2小时后 取快递", NOW)
    assert p.due == datetime(2026, 12, 24, 17, 0, tzinfo=TZ)


def test_time_relative_half_hour():
    p = parse_time_prefix("半小时后 关火", NOW)
    assert p.due == datetime(2026, 12, 24, 15, 30, tzinfo=TZ)


def test_time_daily():
    p = parse_time_prefix("每天 8:00 吃药", NOW)
    assert p.repeat == "daily"
    assert p.due == datetime(2026, 12, 25, 8, 0, tzinfo=TZ)
    assert p.rest == "吃药"


def test_parse_reminder_named_target():
    cmd = parse_reminder("张三 明天 9:00 交房租", "me", "我", USERS, NOW)
    assert cmd.target_userid == "zhangsan"
    assert cmd.target_name == "张三"
    assert cmd.due == datetime(2026, 12, 25, 9, 0, tzinfo=TZ)
    assert cmd.content == "交房租"


def test_parse_reminder_at_target():
    cmd = parse_reminder("@李四 10分钟后 喝水", "me", "我", USERS, NOW)
    assert cmd.target_userid == "lisi"
    assert cmd.content == "喝水"


def test_parse_reminder_self_when_no_name():
    cmd = parse_reminder("明天 9:00 交房租", "me", "我", USERS, NOW)
    assert cmd.target_userid == "me"
    assert cmd.target_name == "我"


def test_parse_reminder_explicit_self():
    cmd = parse_reminder("我 明天 9:00 开会", "me", "我", USERS, NOW)
    assert cmd.target_userid == "me"
    assert cmd.content == "开会"


def test_parse_reminder_unknown_name_raises():
    with pytest.raises(ParseError) as exc:
        parse_reminder("赵六 明天 9:00 交房租", "me", "我", USERS, NOW)
    assert "找不到成员" in str(exc.value)


def test_parse_reminder_missing_time_raises():
    with pytest.raises(ParseError) as exc:
        parse_reminder("张三 交房租", "me", "我", USERS, NOW)
    assert "没识别到时间" in str(exc.value)


def test_parse_reminder_missing_content_raises():
    with pytest.raises(ParseError) as exc:
        parse_reminder("张三 明天 9:00", "me", "我", USERS, NOW)
    assert "缺少提醒内容" in str(exc.value)


def test_time_weekly():
    p = parse_time_prefix("每周 9:00 开周会", NOW)
    assert p.repeat == "weekly"
    assert p.due == datetime(2026, 12, 25, 9, 0, tzinfo=TZ)
    assert p.rest == "开周会"


def test_time_monthly():
    p = parse_time_prefix("每月 20:00 交房租", NOW)
    assert p.repeat == "monthly"
    assert p.due == datetime(2026, 12, 24, 20, 0, tzinfo=TZ)
    assert p.rest == "交房租"


def test_time_workdays_skip_weekend():
    # 2026-12-24 是周四；周五 8:30 已过？NOW 15:00 → 今天已过 → 明天(周五) 8:30
    p = parse_time_prefix("工作日 8:30 打卡", NOW)
    assert p.repeat == "workdays"
    assert p.due == datetime(2026, 12, 25, 8, 30, tzinfo=TZ)
    # 周六早上 9 点的“工作日”应顺延到下周一
    sat = datetime(2026, 12, 26, 7, 0, tzinfo=TZ)
    p2 = parse_time_prefix("工作日 9:00 打卡", sat)
    assert p2.repeat == "workdays"
    assert p2.due == datetime(2026, 12, 28, 9, 0, tzinfo=TZ)


def test_parse_reminder_all_target():
    for word in ("全员", "所有人", "大家"):
        cmd = parse_reminder(f"{word} 明天 9:00 大扫除", "me", "我", USERS, NOW)
        assert cmd.target_userid == "@all"
        assert cmd.target_name == "全员"
        assert cmd.content == "大扫除"
        assert cmd.due == datetime(2026, 12, 25, 9, 0, tzinfo=TZ)