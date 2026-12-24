"""新增功能测试：待办、模板、天气设置、回执、日历、日志、机器人指令。"""

from __future__ import annotations

import asyncio
import re
import time
from datetime import date, datetime, timedelta
from pathlib import Path
from zoneinfo import ZoneInfo

import pytest

from app.config import Config
from app.service import Hub
from app.store import Store
from app.weather import (
    AIR_URL,
    FORECAST_URL,
    INDICES_URL,
    NOW_URL,
    WARNING_URL,
    WeatherError,
    fetch_weather_bundle,
    lookup_city,
    next_daily_at,
)

TZ = ZoneInfo("Asia/Shanghai")


def _weather_bundle(city_name="北京", temp="5", *, warnings=None):
    return {
        "now": {
            "text": "晴", "temp": temp, "feelsLike": "3", "windDir": "微风", "windScale": "1",
            "humidity": "40", "vis": "20", "precip": "0.0", "pressure": "1020",
        },
        "daily": [
            {
                "fxDate": "2026-12-25", "textDay": "晴", "textNight": "晴",
                "tempMin": "1", "tempMax": "10", "windDirDay": "微风", "windScaleDay": "1-3",
                "sunrise": "07:30", "sunset": "16:54", "uvIndex": "2",
            },
            {
                "fxDate": "2026-12-26", "textDay": "多云", "textNight": "阴",
                "tempMin": "0", "tempMax": "8", "windDirDay": "北风", "windScaleDay": "3-4",
                "sunrise": "07:31", "sunset": "16:54", "uvIndex": "3",
            },
        ],
        "air": {"aqi": "88", "category": "良", "primary": "PM2.5"},
        "indices": [
            {"name": "穿衣指数", "category": "冷", "text": "天气较冷，建议穿厚外套等保暖衣物。"},
            {"name": "感冒指数", "category": "较易发", "text": "天气变化大，请注意保暖。"},
            {"name": "洗车指数", "category": "适宜", "text": "天气较好，适合洗车。"},
            {"name": "空气污染扩散条件指数", "category": "良", "text": "气象条件良好，可在室外活动。"},
        ],
        "warnings": list(warnings or []),
    }


class FakeApp:
    ready = True

    def __init__(self):
        self.sent: list[tuple[str, str]] = []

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
        self.replies = []

    async def send_message(self, userid, payload):
        self.sent.append((userid, payload))

    async def reply_stream(self, frame, req_id, content, finish=True):
        self.replies.append(content)

    async def reply_welcome(self, frame, payload):
        self.replies.append(payload)

    async def disconnect(self):
        pass


def _make_hub(tmp_path, **kw):
    cfg = Config(
        api_key="k",
        admin_userids=("a",),
        h5_admin_pin="654321",
        db_path=str(tmp_path / "t.db"),
        **kw,
    )
    store = Store(cfg.db_path)
    fake_app = FakeApp()
    fake_ws = FakeWs()
    hub = Hub(cfg, store, fake_app, fake_ws)
    return cfg, store, hub, fake_app, fake_ws


def _frame(sender: str, text: str):
    return {
        "body": {
            "from": {"userid": sender},
            "chattype": "single",
            "chatid": "",
            "text": {"content": text},
        }
    }


def test_next_daily_at():
    now = datetime(2026, 12, 24, 8, 0, tzinfo=TZ)
    assert next_daily_at(now, "07:30") == datetime(2026, 12, 25, 7, 30, tzinfo=TZ)
    assert next_daily_at(now, "09:00") == datetime(2026, 12, 24, 9, 0, tzinfo=TZ)
    now2 = datetime(2026, 12, 24, 7, 30, tzinfo=TZ)
    assert next_daily_at(now2, "07:30") == datetime(2026, 12, 25, 7, 30, tzinfo=TZ)


def test_store_todos_templates_audit(tmp_path):
    store = Store(str(tmp_path / "s.db"))
    tpls = store.list_templates()
    assert len(tpls) >= 5 and all(t["title"] for t in tpls)
    sys_tpl = tpls[0]
    assert store.delete_template(int(sys_tpl["id"]), "u1", is_admin=False) is False
    assert store.delete_template(int(sys_tpl["id"]), "u1", is_admin=True) is True
    tid = store.add_template("自定义", "内容", "u1")
    assert store.delete_template(tid, "u2", is_admin=False) is False
    assert store.delete_template(tid, "u1", is_admin=False) is True

    todo_id = store.add_todo(creator="u1", title="买菜", assignee_userid="u2", assignee_name="乙", due_date="2026-12-25")
    assert store.list_todos(include_done=False)[0]["title"] == "买菜"
    updated = store.toggle_todo(todo_id, "u2")
    assert updated and updated["done"] == 1 and updated["done_by"] == "u2"
    assert store.list_todos(include_done=False) == []
    assert store.delete_todo(todo_id, "u2", is_admin=False) is False
    assert store.delete_todo(todo_id, "u1", is_admin=False) is True

    store.add_log("u1", "todo_add", "x")
    logs = store.list_logs()
    assert logs[0]["action"] == "todo_add"
    store.set_setting("weather_time", "08:15")
    assert store.get_setting("weather_time") == "08:15"
    store.close()


def test_store_reminder_snooze_pause_confirm(tmp_path):
    store = Store(str(tmp_path / "s.db"))
    future = int(time.time()) + 3600
    rid = store.add_reminder(creator="a", target_userid="b", target_name="乙", content="x", due_at=future, repeat="daily")
    assert store.pause_reminder(rid) is True
    assert store.get_reminder(rid)["status"] == "paused"
    assert store.resume_reminder(rid, future + 60) is True
    assert store.get_reminder(rid)["status"] == "pending"
    assert store.update_reminder(
        rid, target_userid="b", target_name="乙", content="y", due_at=future + 120, repeat="weekly"
    ) is True
    row = store.get_reminder(rid)
    assert row["content"] == "y" and row["repeat"] == "weekly"
    token = row["confirm_token"]
    assert token
    store.mark_sent(rid)
    found = store.get_by_confirm_token(token)
    assert found and found["id"] == rid
    assert store.mark_confirmed(rid) is True
    assert store.mark_confirmed(rid) is False
    store.close()


def test_hub_weather_settings_with_fake_lookup(tmp_path, monkeypatch):
    async def fake_lookup(session, key, keyword):
        return "101020100", "上海"

    monkeypatch.setattr("app.service.lookup_city", fake_lookup)

    async def run():
        cfg, store, hub, _, _ = _make_hub(tmp_path, qweather_api_key="testkey", h5_base_url="https://x.test")
        w = hub.get_weather_settings()
        assert w["configured"] is True and w["city_name"] == "北京"
        w2 = await hub.update_weather_settings(enabled=True, time_str="7:05", city="上海")
        assert w2["enabled"] is True and w2["time"] == "07:05"
        assert w2["city_name"] == "上海" and w2["city_id"] == "101020100"
        assert w2["next_text"]
        w3 = await hub.update_weather_settings(enabled=False, time_str="07:30", city="上海")
        assert w3["enabled"] is False
        await hub.close()

    asyncio.run(run())


def test_bot_commands(tmp_path, monkeypatch):
    async def fake_lookup(session, key, keyword):
        return "101020100", "上海"

    async def fake_fetch(session, key, city_id, city_name):
        return _weather_bundle(city_name)

    monkeypatch.setattr("app.service.lookup_city", fake_lookup)
    monkeypatch.setattr("app.service.fetch_weather_bundle", fake_fetch)

    async def run():
        cfg, store, hub, fake_app, fake_ws = _make_hub(tmp_path, qweather_api_key="k", h5_base_url="https://x.test")
        await hub.on_authenticated()

        # 查天气
        await hub.on_text(_frame("a", "天气"))
        assert "天气速报" in fake_ws.replies[-1] and "现在 晴 5℃" in fake_ws.replies[-1]

        # 立即单发
        await hub.on_text(_frame("a", "发 乙 今晚不回家吃饭"))
        assert "已发送给 乙" in fake_ws.replies[-1]
        assert fake_app.sent[-1][0] == "b" and "今晚不回家吃饭" in fake_app.sent[-1][1]

        # 立即全员通报
        await hub.on_text(_frame("a", "通知 明天上午停水，请提前储水"))
        assert "已向全员通报" in fake_ws.replies[-1]
        assert fake_app.sent[-1][0] == "@all" and "明天上午停水" in fake_app.sent[-1][1]

        # 定时全员通报
        await hub.on_text(_frame("a", "通知 明天 9:00 停水检修"))
        assert "已设置提醒" in fake_ws.replies[-1]
        rows = store.list_pending()
        assert len(rows) == 1 and rows[0]["target_userid"] == "@all" and rows[0]["content"] == "停水检修"

        # 待办
        await hub.on_text(_frame("a", "待办 乙 交房租"))
        assert "已添加待办" in fake_ws.replies[-1]
        todo = store.list_todos()[0]
        assert todo["title"] == "交房租" and todo["assignee_name"] == "乙"
        await hub.on_text(_frame("b", "待办列表"))
        assert "交房租" in fake_ws.replies[-1]
        await hub.on_text(_frame("b", "完成 1"))
        assert "已完成待办" in fake_ws.replies[-1]
        assert store.get_todo(1)["done"] == 1

        # 周期提醒 暂停 / 恢复
        await hub.on_text(_frame("a", "提醒 乙 每天 9:00 吃药"))
        med = [r for r in store.list_pending() if r["content"] == "吃药"][0]
        rid = med["id"]
        await hub.on_text(_frame("a", f"暂停提醒 {rid}"))
        assert store.get_reminder(rid)["status"] == "paused"
        await hub.on_text(_frame("a", f"恢复提醒 {rid}"))
        assert store.get_reminder(rid)["status"] == "pending"

        # 稍后 10分钟：先让一条已发送提醒存在
        rid2 = store.add_reminder(
            creator="a", target_userid="a", target_name="甲", content="喝水",
            due_at=int(time.time()) - 1,
        )
        await hub.process_due()
        sent_row = store.get_reminder(rid2)
        assert sent_row["status"] == "sent"
        assert "https://x.test/c/" in fake_app.sent[-1][1]
        await hub.on_text(_frame("a", "稍后 10分钟"))
        assert "10 分钟后再提醒你" in fake_ws.replies[-1]
        pending = store.list_pending(creator="a")
        assert any(r["content"] == "喝水" and r["repeat"] is None for r in pending)

        # 回执确认链接
        token = sent_row["confirm_token"]
        found = store.get_by_confirm_token(token)
        assert found and found["id"] == rid2
        await hub.close()

    asyncio.run(run())


def test_lookup_city_district_display():
    class FakeResp:
        def __init__(self, data):
            self._data = data

        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            return False

        async def json(self, content_type=None):
            return self._data

    class FakeSession:
        def __init__(self, data):
            self._data = data

        def get(self, *args, **kwargs):
            return FakeResp(self._data)

    district = {
        "code": "200",
        "location": [{"id": "101010300", "name": "朝阳", "adm2": "北京", "adm1": "北京市"}],
    }
    city = {
        "code": "200",
        "location": [{"id": "101010100", "name": "北京", "adm2": "北京", "adm1": "北京市"}],
    }
    assert asyncio.run(lookup_city(FakeSession(district), "k", "朝阳区")) == ("101010300", "北京·朝阳")
    assert asyncio.run(lookup_city(FakeSession(city), "k", "北京")) == ("101010100", "北京（北京市）")


def test_weather_multi_city_times_send_and_retry(tmp_path, monkeypatch):
    mapping = {
        "北京": ("101010100", "北京（北京市）"),
        "朝阳区": ("101010300", "北京·朝阳"),
        "上海": ("101020100", "上海（上海市）"),
    }

    async def fake_lookup(session, key, keyword):
        if keyword in mapping:
            return mapping[keyword]
        raise WeatherError(f"找不到城市「{keyword}」")

    calls = []

    async def fake_fetch(session, key, city_id, city_name):
        calls.append((city_id, city_name))
        return _weather_bundle(city_name, temp=city_id)

    monkeypatch.setattr("app.service.lookup_city", fake_lookup)
    monkeypatch.setattr("app.service.fetch_weather_bundle", fake_fetch)

    async def run():
        cfg, store, hub, fake_app, _ = _make_hub(
            tmp_path, qweather_api_key="k", h5_base_url="https://x.test"
        )
        w = hub.get_weather_settings()
        assert w["times"] == ["07:30"] and w["cities"][0]["id"] == "101010100"

        w2 = await hub.update_weather_settings(
            enabled=True, times=["7:30", "21:00", "7:30"], cities=["朝阳区", "上海", "上海"]
        )
        assert w2["times"] == ["07:30", "21:00"]
        assert [c["name"] for c in w2["cities"]] == ["北京·朝阳", "上海（上海市）"]
        assert w2["next_at"] > int(time.time())
        assert w2["next_at"] <= int(time.time()) + 86400

        text = await hub.send_weather_now("a")
        assert "📍 北京·朝阳" in text and "📍 上海（上海市）" in text
        assert "🕘 " in text and "小云助手" in text and "天气速报" in text
        assert "💨 空气质量 良 · AQI 88（首要 PM2.5）" in text  # 多城市精简块也含空气质量和生活指数
        assert "👕 穿衣：冷" in text
        assert fake_app.sent[-1][0] == "@all"
        # 每个城市只拉取一次完整天气包
        assert calls[-2:] == [("101010300", "北京·朝阳"), ("101020100", "上海（上海市）")]
        assert "手动发送" in store.list_logs(1)[0]["detail"]

        # 定时触发：下一次时间重算到未来
        store.set_setting("weather_next_at", "1")
        await hub.process_weather()
        assert fake_app.sent[-1][0] == "@all"
        assert "📍 北京·朝阳" in fake_app.sent[-1][1] and "天气早报" in fake_app.sent[-1][1]
        assert int(store.get_setting("weather_next_at")) > int(time.time())
        assert "自动" in store.list_logs(1)[0]["detail"]

        # 获取失败：10 分钟后重试，不发送
        async def boom(*args, **kwargs):
            raise WeatherError("接口超时")

        monkeypatch.setattr("app.service.fetch_weather_bundle", boom)
        sent_count = len(fake_app.sent)
        store.set_setting("weather_next_at", "1")
        await hub.process_weather()
        assert len(fake_app.sent) == sent_count
        retry_at = int(store.get_setting("weather_next_at"))
        assert int(time.time()) + 580 <= retry_at <= int(time.time()) + 620

        # 校验
        for bad_kwargs in (
            {"times": [], "cities": ["北京"]},
            {"times": ["25:00"], "cities": ["北京"]},
            {"times": ["07:30"], "cities": []},
            {"times": ["07:30"], "cities": [f"城市{i}" for i in range(9)]},
        ):
            with pytest.raises(WeatherError):
                await hub.update_weather_settings(enabled=True, **bad_kwargs)
        await hub.close()

    asyncio.run(run())


def test_h5_new_features_flow(tmp_path, monkeypatch):
    lookup_map = {
        "上海": ("101020100", "上海（上海市）"),
        "朝阳区": ("101010300", "北京·朝阳"),
        "北京": ("101010100", "北京（北京市）"),
    }

    async def fake_lookup(session, key, keyword):
        return lookup_map.get(keyword, ("101020100", keyword))

    async def fake_fetch(session, key, city_id, city_name):
        return _weather_bundle(city_name, temp=city_id)

    monkeypatch.setattr("app.service.lookup_city", fake_lookup)
    monkeypatch.setattr("app.service.fetch_weather_bundle", fake_fetch)

    from aiohttp import web
    from aiohttp.test_utils import TestClient, TestServer

    from app.h5 import register_h5_routes

    async def run():
        cfg = Config(
            api_key="k",
            admin_userids=("a",),
            h5_admin_pin="654321",
            h5_base_url="https://xyzs.862863.xyz",
            qweather_api_key="testkey",
            db_path=str(tmp_path / "h5f.db"),
        )
        store = Store(cfg.db_path)
        fake_app = FakeApp()
        fake_ws = FakeWs()
        hub = Hub(cfg, store, fake_app, fake_ws)
        await hub.on_authenticated()
        application = web.Application()
        register_h5_routes(application, cfg, hub)

        async with TestClient(TestServer(application)) as client:
            def use(token):
                client.session.cookie_jar.clear()
                client.session.cookie_jar.update_cookies(
                    {"wecom_hub_session": token}, response_url=client.make_url("/")
                )

            r = await client.post("/h5/api/login", json={"userid": "a", "pin": "654321"})
            assert r.status == 200
            admin_token = r.cookies["wecom_hub_session"].value
            use(admin_token)

            # 即时发送：单发 + 全员
            r = await client.post("/h5/api/send", json={"target_userid": "b", "content": "马上回家"})
            assert r.status == 200
            assert (await r.json())["target_name"] == "乙"
            assert fake_app.sent[-1][0] == "b" and "甲" in fake_app.sent[-1][1]
            r = await client.post("/h5/api/send", json={"target_userid": "@all", "content": "全员注意"})
            assert r.status == 200 and fake_app.sent[-1][0] == "@all"

            # 定时全员 + 暂停/恢复/编辑/稍后
            due = (datetime.now(TZ) + timedelta(hours=2)).strftime("%Y-%m-%dT%H:%M")
            r = await client.post(
                "/h5/api/reminders",
                json={"target_userid": "@all", "due": due, "content": "大扫除", "repeat": "daily"},
            )
            assert r.status == 200
            rid = (await r.json())["id"]
            r = await client.post(f"/h5/api/reminders/{rid}/pause")
            assert r.status == 200
            r = await client.get("/h5/api/reminders")
            rows = (await r.json())["reminders"]
            assert len(rows) == 1 and rows[0]["status"] == "paused"
            r = await client.post(f"/h5/api/reminders/{rid}/resume")
            assert r.status == 200
            new_due = (datetime.now(TZ) + timedelta(hours=3)).strftime("%Y-%m-%dT%H:%M")
            r = await client.post(
                f"/h5/api/reminders/{rid}",
                json={"target_userid": "@all", "due": new_due, "content": "大扫除改下午", "repeat": "weekly"},
            )
            assert r.status == 200
            row = store.get_reminder(rid)
            assert row["content"] == "大扫除改下午" and row["repeat"] == "weekly"
            r = await client.post(f"/h5/api/reminders/{rid}/snooze", json={"minutes": 10})
            assert r.status == 200
            active = store.list_active()
            assert any(r["content"] == "大扫除改下午" and r["repeat"] is None for r in active)
            assert store.get_reminder(rid)["repeat"] == "weekly"

            # 回执确认页（免登录）
            rid2 = store.add_reminder(
                creator="a", target_userid="b", target_name="乙", content="吃药",
                due_at=int(time.time()) - 1,
            )
            await hub.process_due()
            sent_row = store.get_reminder(rid2)
            token = sent_row["confirm_token"]
            assert len(token) == 5
            target_msg = [t for uid, t in fake_app.sent if uid == "b"][-1]
            assert "https://xyzs.862863.xyz/c/" + token in target_msg
            assert "━━━━━━━━━━━━━━" in target_msg
            client.session.cookie_jar.clear()
            r = await client.get(f"/c/{token}")
            assert r.status == 200 and "已确认完成" in (await r.text())
            assert store.get_reminder(rid2)["confirmed_at"]
            r = await client.get(f"/c/{token}")
            assert r.status == 200 and "已经确认过啦" in (await r.text())
            r = await client.get("/c/not-a-token")
            assert r.status == 404
            use(admin_token)

            # 待办
            r = await client.post(
                "/h5/api/todos",
                json={"title": "买菜", "assignee_userid": "b", "due_date": "2026-12-25", "remind_time": "9:30"},
            )
            assert r.status == 200
            created_todo = (await r.json())["todo"]
            tid = created_todo["id"]
            assert created_todo["remind_time"] == "09:30"
            r = await client.get("/h5/api/todos")
            todos = (await r.json())["todos"]
            assert len(todos) == 1 and todos[0]["assignee_name"] == "乙"
            assert todos[0]["remind_time"] == "09:30"
            # 只填提醒时间不填日期 / 时间格式错误 都返回 400
            r = await client.post("/h5/api/todos", json={"title": "只有时间", "remind_time": "09:30"})
            assert r.status == 400
            r = await client.post(
                "/h5/api/todos",
                json={"title": "坏时间", "due_date": "2026-12-25", "remind_time": "25:99"},
            )
            assert r.status == 400
            r = await client.post(f"/h5/api/todos/{tid}/toggle")
            assert (await r.json())["todo"]["done"] is True
            r = await client.delete(f"/h5/api/todos/{tid}")
            assert r.status == 200

            # 模板
            r = await client.get("/h5/api/templates")
            assert len((await r.json())["templates"]) >= 5
            r = await client.post("/h5/api/templates", json={"title": "我的模板", "content": "模板内容"})
            assert r.status == 200
            tpl_id = (await r.json())["id"]
            r = await client.delete(f"/h5/api/templates/{tpl_id}")
            assert r.status == 200

            # 日历
            r = await client.get("/h5/api/calendar?month=2026-12")
            assert r.status == 200
            days = (await r.json())["days"]
            assert days  # 有活动日期

            # 纪念日
            today = hub.now().date()
            r = await client.post(
                "/h5/api/anniversaries",
                json={
                    "title": "结婚纪念日",
                    "date": f"{today.year - 5}-{today.month:02d}-{today.day:02d}",
                    "kind": "anniversary",
                    "note": "一起吃顿饭",
                },
            )
            assert r.status == 200
            today_anniv = (await r.json())["anniversary"]
            assert today_anniv["is_today"] is True and today_anniv["days_until"] == 0
            assert today_anniv["years"] == 5 and "今天 · 5 周年" in today_anniv["when_text"]
            tomorrow = today + timedelta(days=1)
            r = await client.post(
                "/h5/api/anniversaries",
                json={
                    "title": "妈妈生日",
                    "date": f"1990-{tomorrow.month:02d}-{tomorrow.day:02d}",
                    "kind": "birthday",
                    "note": "",
                },
            )
            assert r.status == 200
            bday = (await r.json())["anniversary"]
            assert bday["days_until"] == 1 and bday["kind_label"] == "生日" and "岁生日" in bday["when_text"]
            r = await client.post("/h5/api/anniversaries", json={"title": "坏日期", "date": "2026-13-99"})
            assert r.status == 400
            r = await client.post("/h5/api/anniversaries", json={"title": "", "date": str(today)})
            assert r.status == 400
            r = await client.get("/h5/api/anniversaries")
            items = (await r.json())["anniversaries"]
            assert [x["days_until"] for x in items] == [0, 1]
            anniv_today_id = items[0]["id"]

            # 农历纪念日 + 推送时间/开关 + 日历可见
            r = await client.post(
                "/h5/api/anniversaries",
                json={
                    "title": "农历生日",
                    "kind": "birthday",
                    "calendar_type": "lunar",
                    "date": "1990-01-01",
                    "is_leap": False,
                    "remind_time": "8:30",
                    "remind_enabled": True,
                },
            )
            assert r.status == 200
            lunar_anniv = (await r.json())["anniversary"]
            assert lunar_anniv["calendar_type"] == "lunar"
            assert lunar_anniv["lunar_text"] == "农历正月初一"
            assert lunar_anniv["lunar_year"] == 1990 and lunar_anniv["next_date"] == "2027-02-06"
            assert lunar_anniv["days_until"] == 44
            assert lunar_anniv["remind_time"] == "08:30" and lunar_anniv["remind_enabled"] is True
            # 不存在的闰月应报错
            r = await client.post(
                "/h5/api/anniversaries",
                json={
                    "title": "错闰月", "kind": "birthday", "calendar_type": "lunar",
                    "date": "2026-06-01", "is_leap": True,
                },
            )
            assert r.status == 400 and "闰月" in (await r.json())["error"]
            r = await client.post(
                "/h5/api/anniversaries",
                json={"title": "坏时间", "date": str(today), "remind_time": "25:99"},
            )
            assert r.status == 400
            r = await client.get(f"/h5/api/calendar?month={today.strftime('%Y-%m')}")
            cal_days = (await r.json())["days"]
            today_cal = cal_days.get(today.isoformat(), {})
            assert any(a["title"] == "结婚纪念日" for a in today_cal.get("anniversaries", []))
            # 农历按“年月日直接填农历”解释：1990-01-01 即农历 1990 年正月初一
            assert lunar_anniv["lunar_month"] == 1 and lunar_anniv["lunar_day"] == 1
            assert lunar_anniv["date"] == "1990-01-27"  # 农历 1990 正月初一对应的公历日期
            r = await client.get(f"/h5/api/calendar?month={lunar_anniv['next_date'][:7]}")
            cal_days = (await r.json())["days"]
            lunar_day = cal_days.get(lunar_anniv["next_date"], {})
            assert any(a["title"] == "农历生日" for a in lunar_day.get("anniversaries", []))

            # 操作日志（管理员）
            r = await client.get("/h5/api/logs")
            assert r.status == 200
            logs = (await r.json())["logs"]
            actions = {l["action"] for l in logs}
            assert {"reminder_create", "broadcast", "todo_add", "template_add", "anniversary_add"} <= actions

            # 天气设置：多城市 / 多时间 / 立即发送
            r = await client.get("/h5/api/weather")
            w = (await r.json())["weather"]
            assert w["configured"] is True and w["city_name"] == "北京"
            assert w["times"] == ["07:30"] and len(w["cities"]) == 1
            r = await client.post(
                "/h5/api/admin/weather",
                json={"enabled": True, "times": ["7:05", "21:00"], "cities": ["上海", "朝阳区"]},
            )
            assert r.status == 200
            w2 = (await r.json())["weather"]
            assert w2["times"] == ["07:05", "21:00"] and w2["enabled"] is True
            assert w2["time"] == "07:05" and w2["city_name"] == "上海（上海市）"
            assert [c["name"] for c in w2["cities"]] == ["上海（上海市）", "北京·朝阳"]
            # 再次提交已解析的显示名应原样复用，不重新查询
            r = await client.post(
                "/h5/api/admin/weather",
                json={"enabled": True, "times": ["07:05"], "cities": ["上海（上海市）"]},
            )
            assert r.status == 200
            w3 = (await r.json())["weather"]
            assert [c["id"] for c in w3["cities"]] == ["101020100"]
            # 改回两个城市再测立即发送
            r = await client.post(
                "/h5/api/admin/weather",
                json={"enabled": True, "times": ["07:05", "21:00"], "cities": ["上海", "朝阳区"]},
            )
            assert r.status == 200
            r = await client.post(
                "/h5/api/admin/weather", json={"enabled": True, "times": ["25:00"], "cities": ["上海"]}
            )
            assert r.status == 400
            r = await client.post("/h5/api/admin/weather/send", json={})
            assert r.status == 200
            sent_text = (await r.json())["text"]
            assert "📍 上海（上海市）" in sent_text and "📍 北京·朝阳" in sent_text
            assert fake_app.sent[-1][0] == "@all"
            assert "天气速报" in sent_text
            r = await client.get("/h5/api/logs")
            actions = {l["action"] for l in (await r.json())["logs"]}
            assert {"weather_update", "weather_sent"} <= actions

            # 普通成员不能看日志 / 改天气 / 立即发天气 / 删他人纪念日
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": "000000"})
            assert r.status == 401
            r = await client.post("/h5/api/admin/users/b/pin", json={"pin": "2468"})
            assert r.status == 200
            r = await client.post("/h5/api/login", json={"userid": "b", "pin": "2468"})
            assert r.status == 200
            member_token = r.cookies["wecom_hub_session"].value
            use(member_token)
            r = await client.get("/h5/api/logs")
            assert r.status == 403
            r = await client.post(
                "/h5/api/admin/weather", json={"enabled": True, "times": ["07:30"], "cities": ["上海"]}
            )
            assert r.status == 403
            r = await client.post("/h5/api/admin/weather/send", json={})
            assert r.status == 403
            r = await client.get("/h5/api/anniversaries")
            # 纪念日属于个人：普通成员看不到管理员创建的纪念日
            assert r.status == 200 and len((await r.json())["anniversaries"]) == 0
            r = await client.get(f"/h5/api/calendar?month={today.strftime('%Y-%m')}")
            cal_days = (await r.json())["days"]
            assert not any(
                a["title"] == "结婚纪念日"
                for day_data in cal_days.values()
                for a in day_data.get("anniversaries", [])
            )
            # 成员可以创建自己的纪念日，且只有本人可见
            r = await client.post(
                "/h5/api/anniversaries",
                json={
                    "title": "乙的生日", "kind": "birthday",
                    "date": f"{today.year - 30}-{today.month:02d}-{today.day:02d}",
                },
            )
            assert r.status == 200
            r = await client.get("/h5/api/anniversaries")
            assert [a["title"] for a in (await r.json())["anniversaries"]] == ["乙的生日"]
            r = await client.delete(f"/h5/api/anniversaries/{anniv_today_id}")
            assert r.status == 403
            r = await client.post("/h5/api/broadcast", json={"content": "成员也能发全员"})
            assert r.status == 200

        store.close()
        await hub.close()

    asyncio.run(run())


def test_anniversary_lunar_math_and_leap_fallback():
    from app.anniversaries import anniversary_occurrence, anniversary_payload, solar_to_lunar

    assert solar_to_lunar(date(2026, 12, 25))["text"] == "农历冬月十七"
    leap = solar_to_lunar(date(2025, 7, 25))
    assert leap["is_leap"] is True and leap["text"] == "农历闰六月初一"
    # 2 月 29 日公历生日：平年按 2 月 28 日
    occ, years = anniversary_occurrence(
        {"id": 1, "title": "x", "date": "2000-02-29", "kind": "birthday", "calendar_type": "solar"},
        date(2026, 2, 1),
    )
    assert occ == date(2026, 2, 28) and years == 26
    # 闰月纪念日在没有闰月的年份退回平月
    row = {
        "id": 2, "title": "闰月生日", "date": "2025-07-25", "kind": "birthday",
        "calendar_type": "lunar", "lunar_year": 2025, "lunar_month": 6, "lunar_day": 1,
        "is_leap": 1, "remind_time": "09:00", "remind_enabled": 1,
    }
    payload = anniversary_payload(row, date(2026, 12, 24))
    assert payload and payload["next_date"] > "2026-12-24" and payload["lunar_text"] == "农历闰六月初一"


def test_todo_reminder_push_targets_and_dedupe(tmp_path):
    async def run():
        cfg, store, hub, fake_app, _ = _make_hub(tmp_path, h5_base_url="https://x.test")
        now = hub.now()
        due_dt = now - timedelta(minutes=5)
        due = due_dt.date().isoformat()
        remind = due_dt.strftime("%H:%M")
        t1 = store.add_todo(
            creator="a", title="交房租", assignee_userid="b", assignee_name="乙",
            due_date=due, remind_time=remind,
        )
        t2 = store.add_todo(creator="a", title="买菜", due_date=due, remind_time=remind)
        t3 = store.add_todo(creator="a", title="已完成事项", due_date=due, remind_time=remind)
        store.toggle_todo(t3, "a")
        store.add_todo(creator="a", title="只日期不提醒", due_date=due)
        await hub.process_todos()

        msgs_b = [t for uid, t in fake_app.sent if uid == "b"]
        msgs_a = [t for uid, t in fake_app.sent if uid == "a"]
        assert len(msgs_b) == 1 and "交房租" in msgs_b[0] and "待办提醒" in msgs_b[0]
        # 创建者 a：收到指派待办的抄送 + 未指派待办提醒
        assert len(msgs_a) == 2
        assert any("待办已提醒" in t and "交房租" in t for t in msgs_a)
        assert any("待办提醒" in t and "买菜" in t for t in msgs_a)
        assert not any("已完成事项" in t or "只日期不提醒" in t for _, t in fake_app.sent)
        assert not any(uid == "@all" for uid, _ in fake_app.sent)
        assert store.get_todo(t1)["last_notified"] == f"{due} {remind}"
        assert store.get_todo(t2)["last_notified"] == f"{due} {remind}"
        assert any(l["action"] == "todo_sent" for l in store.list_logs())

        # 同一日期时间只推一次
        before = len(fake_app.sent)
        await hub.process_todos()
        assert len(fake_app.sent) == before

        # 未到时间的待办不推
        future = now + timedelta(minutes=5)
        if future.date() == now.date():
            store.add_todo(
                creator="a", title="稍后待办", due_date=future.date().isoformat(),
                remind_time=future.strftime("%H:%M"),
            )
            await hub.process_todos()
            assert not any("稍后待办" in t for _, t in fake_app.sent)
        await hub.close()

    asyncio.run(run())


def test_message_card_layout_and_short_confirm_link(tmp_path, monkeypatch):
    warnings = [
        {
            "typeName": "大风", "level": "蓝色", "status": "active",
            "title": "北京市气象台2026年12月24日16时10分发布大风蓝色预警信号",
            "startTime": "2026-12-24T16:10+08:00", "endTime": "2026-12-25T16:10+08:00",
        },
        {
            "typeName": "寒潮", "level": "蓝色", "status": "active",
            "title": "北京市气象台2026年12月24日16时10分发布寒潮蓝色预警信号",
            "startTime": "2026-12-24T16:10+08:00", "endTime": "2026-12-25T16:10+08:00",
        },
    ]

    async def fake_fetch(session, key, city_id, city_name):
        return _weather_bundle(city_name, warnings=warnings)

    monkeypatch.setattr("app.service.fetch_weather_bundle", fake_fetch)

    async def run():
        cfg, store, hub, fake_app, fake_ws = _make_hub(
            tmp_path, qweather_api_key="k", h5_base_url="https://xyzs.862863.xyz"
        )
        await hub.on_authenticated()
        await hub.on_text(_frame("a", "发 乙 今晚不回家吃饭"))
        msg = fake_app.sent[-1][1]
        assert msg.startswith("📨 甲 的消息\n━━━━━━━━━━━━━━\n")
        assert "今晚不回家吃饭" in msg and "🕘 " in msg
        assert "**" not in msg and "`" not in msg

        await hub.on_text(_frame("a", "通知 明天上午停水，请提前储水"))
        msg = fake_app.sent[-1][1]
        assert msg.startswith("📢 全员通报\n━━━━━━━━━━━━━━\n")
        assert "明天上午停水" in msg and "来自" not in msg.splitlines()[2]

        rid = store.add_reminder(
            creator="a", target_userid="b", target_name="乙", content="吃药",
            due_at=int(time.time()) - 1,
        )
        await hub.process_due()
        target_msg = [t for uid, t in fake_app.sent if uid == "b"][-1]
        assert target_msg.startswith("⏰ 定时提醒\n━━━━━━━━━━━━━━\n吃药\n")
        assert "✅ 完成后请点下方链接确认" in target_msg
        token = store.get_reminder(rid)["confirm_token"]
        assert len(token) == 5
        assert re.search(r"/c/[23456789a-zA-Z]{5}$", target_msg)
        # 创建者收到独立的纯文本卡片通知（不再走 markdown）
        creator_msg = [t for uid, t in fake_app.sent if uid == "a"][-1]
        assert creator_msg.startswith("✅ 提醒已送达\n") and "收件人：乙" in creator_msg
        assert not fake_ws.sent  # 没有 markdown 机器人消息

        text = await hub._build_weather_digest("☀️ 天气早报")
        assert text.startswith("☀️ 天气早报 · 北京\n━━━━━━━━━━━━━━\n")
        assert "📍" not in text
        # 标准版：预警、完整实况、空气质量、今明预报、4 项生活指数
        assert "⚠️ 气象预警" in text and "· 大风蓝色预警（至 12-25 16:10）" in text
        assert "🌡 现在 晴 5℃（体感 3℃）" in text
        assert "🌬 微风 1 级 · 湿度 40% · 能见度 20km" in text
        assert "💨 空气质量 良 · AQI 88（首要 PM2.5）" in text
        assert "📅 今天 晴 1~10℃ · 微风 1-3 级" in text
        assert "🌅 日出 07:30 / 日落 16:54 · 紫外线 最弱" in text
        assert "👕 穿衣：冷，建议穿厚外套等保暖衣物" in text
        assert "🤧 感冒：较易发，请注意保暖" in text
        assert "🚗 洗车：适宜" in text and "🪟 空气扩散：良" in text
        assert "📅 明天 多云转阴 0~8℃ · 北风 3-4 级" in text
        assert text.endswith("小云助手") and "━━━━━━━━━━━━━━" in text
        await hub.close()

    asyncio.run(run())


def test_weather_bundle_optional_failures_and_mandatory_errors():
    class FakeResp:
        def __init__(self, data):
            self.data = data

        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            return False

        async def json(self, content_type=None):
            return self.data

    class FakeSession:
        def __init__(self, responses):
            self.responses = responses
            self.calls = []

        def get(self, url, params=None, timeout=None):
            self.calls.append((url, dict(params or {})))
            result = self.responses[url]
            if isinstance(result, Exception):
                raise result
            return FakeResp(result)

    async def run():
        session = FakeSession({
            NOW_URL: {"code": "200", "now": {"text": "霾", "temp": "-1", "feelsLike": "-4"}},
            FORECAST_URL: {"code": "200", "daily": [{"fxDate": "2026-12-24", "textDay": "阴", "tempMin": "-4", "tempMax": "1"}]},
            AIR_URL: {"code": "200", "now": {"aqi": "104", "category": "轻度污染", "primary": "PM2.5"}},
            INDICES_URL: OSError("indices timeout"),
            WARNING_URL: {"code": "200", "warning": [
                {"typeName": "大风", "level": "蓝色", "status": "active", "endTime": "2026-12-25T16:10+08:00"},
                {"typeName": "暴雨", "level": "蓝色", "status": "expired", "endTime": "2026-12-24T08:00+08:00"},
            ]},
        })
        bundle = await fetch_weather_bundle(session, "k", "101010100", "北京")
        assert bundle["now"]["temp"] == "-1"
        assert bundle["air"]["aqi"] == "104"
        assert bundle["indices"] == []  # 生活指数失败自动省略
        assert [w["typeName"] for w in bundle["warnings"]] == ["大风"]  # 只保留 active 预警
        idx_params = [p for url, p in session.calls if url == INDICES_URL][0]
        assert idx_params["type"] == "0" and idx_params["location"] == "101010100"

        # 必需接口返回错误码时整体抛 WeatherError
        session2 = FakeSession({
            NOW_URL: {"code": "200", "now": {"text": "晴", "temp": "5"}},
            FORECAST_URL: {"code": "402", "message": "quota exceeded"},
            AIR_URL: {"code": "200", "now": {}},
            INDICES_URL: {"code": "200", "daily": []},
            WARNING_URL: {"code": "200", "warning": []},
        })
        with pytest.raises(WeatherError):
            await fetch_weather_bundle(session2, "k", "101010100", "北京")

    asyncio.run(run())


def test_anniversary_push_time_switch_and_dedupe(tmp_path):
    async def run():
        cfg, store, hub, fake_app, _ = _make_hub(tmp_path, h5_base_url="https://x.test")
        today = hub.now().date()
        aid = store.add_anniversary(
            creator="a", title="结婚纪念日",
            date=f"{today.year - 5}-{today.month:02d}-{today.day:02d}",
            kind="anniversary", calendar_type="solar", remind_time="00:00", remind_enabled=True,
        )
        store.add_anniversary(
            creator="a", title="关闭提醒的生日",
            date=f"{today.year - 30}-{today.month:02d}-{today.day:02d}",
            kind="birthday", calendar_type="solar", remind_time="00:00", remind_enabled=False,
        )
        bid = store.add_anniversary(
            creator="b", title="乙的生日",
            date=f"{today.year - 28}-{today.month:02d}-{today.day:02d}",
            kind="birthday", calendar_type="solar", remind_time="00:00", remind_enabled=True,
        )
        await hub.process_anniversaries()
        # 纪念日属于个人：只推给创建者，不再全员 @all
        sent = [t for uid, t in fake_app.sent if uid == "a"]
        assert len(sent) == 1
        assert sent[0].startswith("🎂 纪念日提醒\n━━━━━━━━━━━━━━\n今天是「结婚纪念日」")
        assert "5 周年" in sent[0] and "━━━━━━━━━━━━━━" in sent[0] and "小云助手" in sent[0]
        sent_b = [t for uid, t in fake_app.sent if uid == "b"]
        assert len(sent_b) == 1 and "乙的生日" in sent_b[0]
        assert not any(uid == "@all" for uid, _ in fake_app.sent)
        assert store.get_anniversary(aid)["last_notified"] == today.isoformat()
        assert store.get_anniversary(bid)["last_notified"] == today.isoformat()
        assert any(l["action"] == "anniversary_sent" for l in store.list_logs())
        # 同一天不重复推送
        await hub.process_anniversaries()
        assert len([t for uid, t in fake_app.sent if uid == "a"]) == 1
        assert len([t for uid, t in fake_app.sent if uid == "b"]) == 1

        # 还没到推送时间：不发送
        future = hub.now() + timedelta(minutes=5)
        if future.date() == today:
            store.add_anniversary(
                creator="a", title="稍后推送", date=f"{today.year - 2}-{today.month:02d}-{today.day:02d}",
                kind="anniversary", remind_time=future.strftime("%H:%M"), remind_enabled=True,
            )
            await hub.process_anniversaries()
            assert not any("稍后推送" in t for _, t in fake_app.sent)

        # 失败后 10 分钟重试，不标记已推送
        class BoomApp(FakeApp):
            async def send_text(self, userid, content):
                raise RuntimeError("boom")

        hub.app = BoomApp()
        hub._anniv_retry.clear()
        store._conn.execute("UPDATE anniversaries SET last_notified='' WHERE id=?", (aid,))
        store._conn.commit()
        await hub.process_anniversaries()
        assert store.get_anniversary(aid)["last_notified"] == ""
        await hub.close()

    asyncio.run(run())


def test_h5_uses_custom_modal_not_native_dialogs():
    root = Path(__file__).resolve().parents[1]
    html = (root / "app" / "static" / "index.html").read_text(encoding="utf-8")
    assert not re.search(r"\b(confirm|prompt|alert)\s*\(", html)
    for needle in (
        'id="modalMask"', "function uiConfirm", "function uiPrompt",
        'id="annivLunar"', 'id="annivYear"', 'id="annivMonth"', 'id="annivDay"',
        'id="annivTime"', 'id="annivRemind"',
    ):
        assert needle in html
    assert "向全员推送" not in html and "向我推送" in html
    assert "annivLunarYear" not in html and "annivCalType" not in html
    assert 'id="annivYear" type="text" inputmode="numeric"' in html
    assert 'id="todoTime"' in html and "只填日期不填时间不推送" in html