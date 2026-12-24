"""存储与调度辅助测试。"""

from datetime import datetime
from zoneinfo import ZoneInfo

from app.service import next_due
from app.store import Store

TZ = ZoneInfo("Asia/Shanghai")


def test_next_due_daily_weekly():
    d = datetime(2026, 12, 24, 9, 0, tzinfo=TZ)
    assert next_due(d, "daily") == datetime(2026, 12, 25, 9, 0, tzinfo=TZ)
    assert next_due(d, "weekly") == datetime(2026, 12, 31, 9, 0, tzinfo=TZ)


def test_next_due_monthly_clamps_day():
    d = datetime(2027, 1, 31, 9, 0, tzinfo=TZ)
    assert next_due(d, "monthly") == datetime(2027, 2, 28, 9, 0, tzinfo=TZ)
    d2 = datetime(2026, 12, 24, 9, 0, tzinfo=TZ)
    assert next_due(d2, "monthly") == datetime(2027, 1, 24, 9, 0, tzinfo=TZ)


def test_next_due_workdays_skips_weekend():
    # 2026-12-25 是周五
    fri = datetime(2026, 12, 25, 8, 30, tzinfo=TZ)
    assert next_due(fri, "workdays") == datetime(2026, 12, 28, 8, 30, tzinfo=TZ)


def test_store_h5_users_sync_and_pin(tmp_path):
    store = Store(str(tmp_path / "t.db"))
    store.sync_h5_users(
        [{"userid": "a", "name": "甲"}, {"userid": "b", "name": "乙"}],
        ("a",),
    )
    rows = {r["userid"]: r for r in store.list_h5_users()}
    assert rows["a"]["is_admin"] == 1 and rows["b"]["is_admin"] == 0
    assert rows["a"]["has_pin"] == 0

    store.set_h5_pin("a", "hash", "salt")
    rows = {r["userid"]: r for r in store.list_h5_users()}
    assert rows["a"]["has_pin"] == 1

    # 再次同步不覆盖已有登录码，并更新姓名
    store.sync_h5_users([{"userid": "a", "name": "甲改名"}, {"userid": "c", "name": "丙"}], ("a",))
    u = store.get_h5_user("a")
    assert u["name"] == "甲改名" and u["pin_hash"] == "hash"
    assert store.get_h5_user("c") is not None
    store.close()


def test_store_cancel_permissions_and_history(tmp_path):
    store = Store(str(tmp_path / "t.db"))
    rid = store.add_reminder(
        creator="a", target_userid="b", target_name="乙", content="x", due_at=1
    )
    assert store.cancel_reminder(rid, actor="c") is False
    assert store.cancel_reminder(rid, actor="c", is_admin=True) is True
    assert store.list_pending() == []
    recent = store.list_recent(creator="a")
    assert len(recent) == 1 and recent[0]["status"] == "cancelled"
    assert store.list_recent(creator="b") == []
    store.close()