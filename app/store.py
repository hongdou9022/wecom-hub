"""SQLite 存储：提醒、待办、模板、设置、操作日志与 H5 独立账号。"""

from __future__ import annotations

import secrets
import sqlite3
import threading
import time
from pathlib import Path
from typing import Any


_SCHEMA = """
CREATE TABLE IF NOT EXISTS reminders (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    creator     TEXT    NOT NULL,
    target_userid TEXT  NOT NULL,
    target_name TEXT    NOT NULL DEFAULT '',
    content     TEXT    NOT NULL,
    due_at      INTEGER NOT NULL,
    repeat      TEXT,
    chattype    TEXT    NOT NULL DEFAULT '',
    chatid      TEXT    NOT NULL DEFAULT '',
    status      TEXT    NOT NULL DEFAULT 'pending',
    retries     INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL,
    sent_at     INTEGER,
    confirm_token TEXT,
    confirmed_at  INTEGER,
    nagged_at     INTEGER,
    escalated_at  INTEGER
);
CREATE INDEX IF NOT EXISTS idx_reminders_due ON reminders(status, due_at);

CREATE TABLE IF NOT EXISTS h5_users (
    userid      TEXT PRIMARY KEY,
    name        TEXT NOT NULL DEFAULT '',
    pin_hash    TEXT,
    pin_salt    TEXT,
    is_admin    INTEGER NOT NULL DEFAULT 0,
    updated_at  INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS todos (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    creator       TEXT NOT NULL,
    title         TEXT NOT NULL,
    assignee_userid TEXT NOT NULL DEFAULT '',
    assignee_name TEXT NOT NULL DEFAULT '',
    due_date      TEXT NOT NULL DEFAULT '',
    remind_time   TEXT NOT NULL DEFAULT '',
    last_notified TEXT NOT NULL DEFAULT '',
    done          INTEGER NOT NULL DEFAULT 0,
    done_by       TEXT NOT NULL DEFAULT '',
    done_at       INTEGER,
    created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_todos_done ON todos(done, id);

CREATE TABLE IF NOT EXISTS templates (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    title       TEXT NOT NULL,
    content     TEXT NOT NULL,
    created_by  TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS anniversaries (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    title       TEXT NOT NULL,
    date        TEXT NOT NULL,
    kind        TEXT NOT NULL DEFAULT 'anniversary',
    note        TEXT NOT NULL DEFAULT '',
    creator     TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    calendar_type TEXT NOT NULL DEFAULT 'solar',
    lunar_year  INTEGER,
    lunar_month INTEGER,
    lunar_day   INTEGER,
    is_leap     INTEGER NOT NULL DEFAULT 0,
    remind_time TEXT NOT NULL DEFAULT '09:00',
    remind_enabled INTEGER NOT NULL DEFAULT 1,
    last_notified TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_anniv_month_day ON anniversaries(date);

CREATE TABLE IF NOT EXISTS audit_logs (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    ts      INTEGER NOT NULL,
    actor   TEXT NOT NULL DEFAULT '',
    action  TEXT NOT NULL,
    detail  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_logs(ts);
"""

_REMINDER_MIGRATIONS = {
    "confirm_token": "ALTER TABLE reminders ADD COLUMN confirm_token TEXT",
    "confirmed_at": "ALTER TABLE reminders ADD COLUMN confirmed_at INTEGER",
    "nagged_at": "ALTER TABLE reminders ADD COLUMN nagged_at INTEGER",
    "escalated_at": "ALTER TABLE reminders ADD COLUMN escalated_at INTEGER",
}

_TODO_MIGRATIONS = {
    "remind_time": "ALTER TABLE todos ADD COLUMN remind_time TEXT NOT NULL DEFAULT ''",
    "last_notified": "ALTER TABLE todos ADD COLUMN last_notified TEXT NOT NULL DEFAULT ''",
}

_ANNIVERSARY_MIGRATIONS = {
    "calendar_type": "ALTER TABLE anniversaries ADD COLUMN calendar_type TEXT NOT NULL DEFAULT 'solar'",
    "lunar_year": "ALTER TABLE anniversaries ADD COLUMN lunar_year INTEGER",
    "lunar_month": "ALTER TABLE anniversaries ADD COLUMN lunar_month INTEGER",
    "lunar_day": "ALTER TABLE anniversaries ADD COLUMN lunar_day INTEGER",
    "is_leap": "ALTER TABLE anniversaries ADD COLUMN is_leap INTEGER NOT NULL DEFAULT 0",
    "remind_time": "ALTER TABLE anniversaries ADD COLUMN remind_time TEXT NOT NULL DEFAULT '09:00'",
    "remind_enabled": "ALTER TABLE anniversaries ADD COLUMN remind_enabled INTEGER NOT NULL DEFAULT 1",
    "last_notified": "ALTER TABLE anniversaries ADD COLUMN last_notified TEXT NOT NULL DEFAULT ''",
}

_DEFAULT_TEMPLATES = [
    ("停水通知", "明天上午 9 点停水，请提前储水。"),
    ("聚餐改时间", "周六家庭聚餐改到晚上 6 点，地点不变。"),
    ("接孩子", "今天放学我去接孩子，不用等。"),
    ("吃药提醒", "到点吃药了，别忘了。"),
    ("交房租", "记得交房租。"),
]


class Store:
    def __init__(self, path: str) -> None:
        Path(path).parent.mkdir(parents=True, exist_ok=True)
        self._lock = threading.Lock()
        self._conn = sqlite3.connect(path, check_same_thread=False)
        self._conn.row_factory = sqlite3.Row
        with self._lock:
            self._conn.executescript(_SCHEMA)
            self._migrate_reminders()
            self._migrate_todos()
            self._migrate_anniversaries()
            self._seed_templates()
            self._conn.commit()

    def _migrate_reminders(self) -> None:
        cols = {r["name"] for r in self._conn.execute("PRAGMA table_info(reminders)").fetchall()}
        for col, sql in _REMINDER_MIGRATIONS.items():
            if col not in cols:
                self._conn.execute(sql)

    def _migrate_todos(self) -> None:
        cols = {r["name"] for r in self._conn.execute("PRAGMA table_info(todos)").fetchall()}
        for col, sql in _TODO_MIGRATIONS.items():
            if col not in cols:
                self._conn.execute(sql)

    def _migrate_anniversaries(self) -> None:
        cols = {r["name"] for r in self._conn.execute("PRAGMA table_info(anniversaries)").fetchall()}
        for col, sql in _ANNIVERSARY_MIGRATIONS.items():
            if col not in cols:
                self._conn.execute(sql)

    def _seed_templates(self) -> None:
        row = self._conn.execute(
            "SELECT value FROM settings WHERE key = 'templates_seeded'"
        ).fetchone()
        if row is not None:
            return
        count = self._conn.execute("SELECT COUNT(*) AS n FROM templates").fetchone()["n"]
        if count == 0:
            now = int(time.time())
            for title, content in _DEFAULT_TEMPLATES:
                self._conn.execute(
                    "INSERT INTO templates (title, content, created_by, created_at) VALUES (?, ?, 'system', ?)",
                    (title, content, now),
                )
        self._conn.execute(
            "INSERT OR REPLACE INTO settings (key, value) VALUES ('templates_seeded', '1')"
        )

    def close(self) -> None:
        with self._lock:
            self._conn.close()

    # ---------- 设置 ----------

    def get_setting(self, key: str, default: str | None = None) -> str | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT value FROM settings WHERE key = ?", (key,)
            ).fetchone()
        return row["value"] if row else default

    def set_setting(self, key: str, value: str) -> None:
        with self._lock:
            self._conn.execute(
                "INSERT INTO settings (key, value) VALUES (?, ?) "
                "ON CONFLICT(key) DO UPDATE SET value = excluded.value",
                (key, str(value)),
            )
            self._conn.commit()

    # ---------- 提醒 ----------

    def _new_confirm_token(self) -> str:
        """5 位短回执码（去除易混淆字符），保证库内唯一。"""
        alphabet = "23456789abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ"
        for _ in range(30):
            token = "".join(secrets.choice(alphabet) for _ in range(5))
            hit = self._conn.execute(
                "SELECT 1 FROM reminders WHERE confirm_token = ? LIMIT 1", (token,)
            ).fetchone()
            if not hit:
                return token
        return secrets.token_urlsafe(8)

    def add_reminder(
        self,
        *,
        creator: str,
        target_userid: str,
        target_name: str,
        content: str,
        due_at: int,
        repeat: str | None = None,
        chattype: str = "",
        chatid: str = "",
    ) -> int:
        with self._lock:
            cur = self._conn.execute(
                """INSERT INTO reminders
                   (creator, target_userid, target_name, content, due_at, repeat,
                    chattype, chatid, status, retries, created_at, confirm_token)
                   VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?, ?)""",
                (
                    creator,
                    target_userid,
                    target_name,
                    content,
                    due_at,
                    repeat,
                    chattype,
                    chatid,
                    int(time.time()),
                    self._new_confirm_token(),
                ),
            )
            self._conn.commit()
            return int(cur.lastrowid)

    def get_reminder(self, reminder_id: int) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM reminders WHERE id = ?", (reminder_id,)
            ).fetchone()
        return dict(row) if row else None

    def list_pending(self, creator: str | None = None, limit: int = 50) -> list[dict[str, Any]]:
        sql = "SELECT * FROM reminders WHERE status = 'pending'"
        params: list[Any] = []
        if creator is not None:
            sql += " AND creator = ?"
            params.append(creator)
        sql += " ORDER BY due_at ASC, id ASC LIMIT ?"
        params.append(limit)
        with self._lock:
            rows = self._conn.execute(sql, params).fetchall()
        return [dict(r) for r in rows]

    def list_active(self, creator: str | None = None, limit: int = 100) -> list[dict[str, Any]]:
        """待提醒 + 已暂停的提醒（暂停的排在后面）。"""
        sql = "SELECT * FROM reminders WHERE status IN ('pending', 'paused')"
        params: list[Any] = []
        if creator is not None:
            sql += " AND creator = ?"
            params.append(creator)
        sql += (
            " ORDER BY CASE status WHEN 'pending' THEN 0 ELSE 1 END, due_at ASC, id ASC LIMIT ?"
        )
        params.append(limit)
        with self._lock:
            rows = self._conn.execute(sql, params).fetchall()
        return [dict(r) for r in rows]

    def list_recent(self, creator: str | None = None, limit: int = 30) -> list[dict[str, Any]]:
        sql = "SELECT * FROM reminders WHERE status NOT IN ('pending', 'paused')"
        params: list[Any] = []
        if creator is not None:
            sql += " AND creator = ?"
            params.append(creator)
        sql += " ORDER BY id DESC LIMIT ?"
        params.append(limit)
        with self._lock:
            rows = self._conn.execute(sql, params).fetchall()
        return [dict(r) for r in rows]

    def count_pending(self) -> int:
        with self._lock:
            row = self._conn.execute(
                "SELECT COUNT(*) AS n FROM reminders WHERE status = 'pending'"
            ).fetchone()
        return int(row["n"])

    def update_reminder(
        self,
        reminder_id: int,
        *,
        target_userid: str,
        target_name: str,
        content: str,
        due_at: int,
        repeat: str | None,
    ) -> bool:
        with self._lock:
            cur = self._conn.execute(
                """UPDATE reminders
                   SET target_userid = ?, target_name = ?, content = ?, due_at = ?, repeat = ?,
                       retries = 0
                   WHERE id = ? AND status IN ('pending', 'paused')""",
                (target_userid, target_name, content, due_at, repeat, reminder_id),
            )
            self._conn.commit()
            return cur.rowcount > 0

    def set_due(self, reminder_id: int, due_at: int) -> bool:
        with self._lock:
            cur = self._conn.execute(
                "UPDATE reminders SET due_at = ?, retries = 0 WHERE id = ? AND status = 'pending'",
                (due_at, reminder_id),
            )
            self._conn.commit()
            return cur.rowcount > 0

    def pause_reminder(self, reminder_id: int) -> bool:
        with self._lock:
            cur = self._conn.execute(
                "UPDATE reminders SET status = 'paused' "
                "WHERE id = ? AND status = 'pending' AND repeat IS NOT NULL AND repeat != ''",
                (reminder_id,),
            )
            self._conn.commit()
            return cur.rowcount > 0

    def resume_reminder(self, reminder_id: int, next_due_at: int) -> bool:
        with self._lock:
            cur = self._conn.execute(
                "UPDATE reminders SET status = 'pending', due_at = ?, retries = 0 "
                "WHERE id = ? AND status = 'paused'",
                (next_due_at, reminder_id),
            )
            self._conn.commit()
            return cur.rowcount > 0

    def cancel_reminder(self, reminder_id: int, actor: str, is_admin: bool = False) -> bool:
        with self._lock:
            row = self._conn.execute(
                "SELECT creator, status FROM reminders WHERE id = ?", (reminder_id,)
            ).fetchone()
            if not row or row["status"] not in ("pending", "paused"):
                return False
            if not is_admin and row["creator"] != actor:
                return False
            self._conn.execute(
                "UPDATE reminders SET status = 'cancelled' WHERE id = ?", (reminder_id,)
            )
            self._conn.commit()
            return True

    def due_reminders(self, now_ts: int, limit: int = 20) -> list[dict[str, Any]]:
        with self._lock:
            rows = self._conn.execute(
                """SELECT * FROM reminders
                   WHERE status = 'pending' AND due_at <= ?
                   ORDER BY due_at ASC, id ASC LIMIT ?""",
                (now_ts, limit),
            ).fetchall()
        return [dict(r) for r in rows]

    def mark_sent(self, reminder_id: int) -> None:
        with self._lock:
            self._conn.execute(
                "UPDATE reminders SET status = 'sent', sent_at = ? WHERE id = ?",
                (int(time.time()), reminder_id),
            )
            self._conn.commit()

    def mark_retry(self, reminder_id: int, retries: int, next_due_at: int, max_retries: int = 5) -> None:
        with self._lock:
            if retries >= max_retries:
                self._conn.execute(
                    "UPDATE reminders SET status = 'failed', retries = ? WHERE id = ?",
                    (retries, reminder_id),
                )
            else:
                self._conn.execute(
                    "UPDATE reminders SET retries = ?, due_at = ? WHERE id = ?",
                    (retries, next_due_at, reminder_id),
                )
            self._conn.commit()

    # ---------- 回执确认 / 催办 ----------

    def set_confirm_token(self, reminder_id: int, token: str) -> None:
        with self._lock:
            self._conn.execute(
                "UPDATE reminders SET confirm_token = ? WHERE id = ?", (token, reminder_id)
            )
            self._conn.commit()

    def get_by_confirm_token(self, token: str) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM reminders WHERE confirm_token = ?", (token,)
            ).fetchone()
        return dict(row) if row else None

    def mark_confirmed(self, reminder_id: int) -> bool:
        """标记已确认；返回是否本次新确认。"""
        with self._lock:
            cur = self._conn.execute(
                "UPDATE reminders SET confirmed_at = ? WHERE id = ? AND confirmed_at IS NULL",
                (int(time.time()), reminder_id),
            )
            self._conn.commit()
            return cur.rowcount > 0

    def unconfirmed_for_nag(self, before_ts: int, limit: int = 20) -> list[dict[str, Any]]:
        with self._lock:
            rows = self._conn.execute(
                """SELECT * FROM reminders
                   WHERE status = 'sent' AND target_userid != '@all' AND confirmed_at IS NULL
                     AND nagged_at IS NULL AND sent_at IS NOT NULL AND sent_at <= ?
                   ORDER BY sent_at ASC LIMIT ?""",
                (before_ts, limit),
            ).fetchall()
        return [dict(r) for r in rows]

    def unconfirmed_for_escalate(self, before_ts: int, limit: int = 20) -> list[dict[str, Any]]:
        with self._lock:
            rows = self._conn.execute(
                """SELECT * FROM reminders
                   WHERE status = 'sent' AND target_userid != '@all' AND confirmed_at IS NULL
                     AND escalated_at IS NULL AND creator != '' AND creator != target_userid
                     AND sent_at IS NOT NULL AND sent_at <= ?
                   ORDER BY sent_at ASC LIMIT ?""",
                (before_ts, limit),
            ).fetchall()
        return [dict(r) for r in rows]

    def mark_nagged(self, reminder_id: int, ts: int) -> None:
        with self._lock:
            self._conn.execute(
                "UPDATE reminders SET nagged_at = ? WHERE id = ?", (ts, reminder_id)
            )
            self._conn.commit()

    def mark_escalated(self, reminder_id: int, ts: int) -> None:
        with self._lock:
            self._conn.execute(
                "UPDATE reminders SET escalated_at = ? WHERE id = ?", (ts, reminder_id)
            )
            self._conn.commit()

    def latest_sent_for_target(self, userid: str, since_ts: int) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                """SELECT * FROM reminders
                   WHERE status = 'sent' AND target_userid = ? AND sent_at >= ?
                   ORDER BY sent_at DESC, id DESC LIMIT 1""",
                (userid, since_ts),
            ).fetchone()
        return dict(row) if row else None

    # ---------- H5 账号 ----------

    def sync_h5_users(self, users: list[dict[str, Any]], admin_ids: tuple[str, ...]) -> None:
        """把企业微信通讯录同步进 h5_users：新增缺的成员、更新姓名和管理员标记，不动已有登录码。"""
        now = int(time.time())
        with self._lock:
            for u in users:
                uid = str(u.get("userid", "")).strip()
                if not uid:
                    continue
                name = str(u.get("name", "") or uid)
                is_admin = 1 if (uid in admin_ids) else 0
                existing = self._conn.execute(
                    "SELECT userid FROM h5_users WHERE userid = ?", (uid,)
                ).fetchone()
                if existing:
                    if admin_ids:
                        self._conn.execute(
                            "UPDATE h5_users SET name = ?, is_admin = ?, updated_at = ? WHERE userid = ?",
                            (name, is_admin, now, uid),
                        )
                    else:
                        self._conn.execute(
                            "UPDATE h5_users SET name = ?, updated_at = ? WHERE userid = ?",
                            (name, now, uid),
                        )
                else:
                    self._conn.execute(
                        "INSERT INTO h5_users (userid, name, is_admin, updated_at) VALUES (?, ?, ?, ?)",
                        (uid, name, is_admin, now),
                    )
            self._conn.commit()

    def get_h5_user(self, userid: str) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM h5_users WHERE userid = ?", (userid,)
            ).fetchone()
        return dict(row) if row else None

    def list_h5_users(self) -> list[dict[str, Any]]:
        with self._lock:
            rows = self._conn.execute(
                "SELECT userid, name, pin_hash IS NOT NULL AS has_pin, is_admin, updated_at "
                "FROM h5_users ORDER BY is_admin DESC, name ASC"
            ).fetchall()
        return [dict(r) for r in rows]

    def set_h5_pin(self, userid: str, pin_hash: str, pin_salt: str) -> bool:
        with self._lock:
            cur = self._conn.execute(
                "UPDATE h5_users SET pin_hash = ?, pin_salt = ?, updated_at = ? WHERE userid = ?",
                (pin_hash, pin_salt, int(time.time()), userid),
            )
            self._conn.commit()
            return cur.rowcount > 0

    # ---------- 共享待办 ----------

    def add_todo(
        self,
        *,
        creator: str,
        title: str,
        assignee_userid: str = "",
        assignee_name: str = "",
        due_date: str = "",
        remind_time: str = "",
    ) -> int:
        with self._lock:
            cur = self._conn.execute(
                """INSERT INTO todos
                   (creator, title, assignee_userid, assignee_name, due_date, remind_time, done, created_at)
                   VALUES (?, ?, ?, ?, ?, ?, 0, ?)""",
                (creator, title, assignee_userid, assignee_name, due_date, remind_time, int(time.time())),
            )
            self._conn.commit()
            return int(cur.lastrowid)

    def mark_todo_notified(self, todo_id: int, key: str) -> None:
        with self._lock:
            self._conn.execute(
                "UPDATE todos SET last_notified = ? WHERE id = ?", (key, todo_id)
            )
            self._conn.commit()

    def get_todo(self, todo_id: int) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute("SELECT * FROM todos WHERE id = ?", (todo_id,)).fetchone()
        return dict(row) if row else None

    def list_todos(self, include_done: bool = True) -> list[dict[str, Any]]:
        sql = "SELECT * FROM todos"
        if not include_done:
            sql += " WHERE done = 0"
        sql += (
            " ORDER BY done ASC, CASE WHEN due_date = '' THEN 1 ELSE 0 END, "
            "due_date ASC, id DESC"
        )
        with self._lock:
            rows = self._conn.execute(sql).fetchall()
        return [dict(r) for r in rows]

    def toggle_todo(self, todo_id: int, actor: str) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute("SELECT * FROM todos WHERE id = ?", (todo_id,)).fetchone()
            if not row:
                return None
            new_done = 0 if row["done"] else 1
            now = int(time.time()) if new_done else None
            self._conn.execute(
                "UPDATE todos SET done = ?, done_by = ?, done_at = ? WHERE id = ?",
                (new_done, actor if new_done else "", now, todo_id),
            )
            self._conn.commit()
            updated = self._conn.execute("SELECT * FROM todos WHERE id = ?", (todo_id,)).fetchone()
        return dict(updated) if updated else None

    def delete_todo(self, todo_id: int, actor: str, is_admin: bool = False) -> bool:
        with self._lock:
            row = self._conn.execute(
                "SELECT creator FROM todos WHERE id = ?", (todo_id,)
            ).fetchone()
            if not row:
                return False
            if not is_admin and row["creator"] != actor:
                return False
            self._conn.execute("DELETE FROM todos WHERE id = ?", (todo_id,))
            self._conn.commit()
            return True

    # ---------- 常用模板 ----------

    def list_templates(self) -> list[dict[str, Any]]:
        with self._lock:
            rows = self._conn.execute(
                "SELECT * FROM templates ORDER BY id ASC"
            ).fetchall()
        return [dict(r) for r in rows]

    def add_template(self, title: str, content: str, created_by: str) -> int:
        with self._lock:
            cur = self._conn.execute(
                "INSERT INTO templates (title, content, created_by, created_at) VALUES (?, ?, ?, ?)",
                (title, content, created_by, int(time.time())),
            )
            self._conn.commit()
            return int(cur.lastrowid)

    def delete_template(self, template_id: int, actor: str, is_admin: bool = False) -> bool:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM templates WHERE id = ?", (template_id,)
            ).fetchone()
            if not row:
                return False
            if row["created_by"] == "system":
                if not is_admin:
                    return False
            elif not is_admin and row["created_by"] != actor:
                return False
            self._conn.execute("DELETE FROM templates WHERE id = ?", (template_id,))
            self._conn.commit()
            return True

    # ---------- 纪念日 ----------

    def add_anniversary(
        self,
        *,
        creator: str,
        title: str,
        date: str,
        kind: str = "anniversary",
        note: str = "",
        calendar_type: str = "solar",
        lunar_year: int | None = None,
        lunar_month: int | None = None,
        lunar_day: int | None = None,
        is_leap: bool = False,
        remind_time: str = "09:00",
        remind_enabled: bool = True,
    ) -> int:
        with self._lock:
            cur = self._conn.execute(
                """INSERT INTO anniversaries
                   (title, date, kind, note, creator, created_at, calendar_type,
                    lunar_year, lunar_month, lunar_day, is_leap, remind_time, remind_enabled, last_notified)
                   VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')""",
                (
                    title, date, kind, note, creator, int(time.time()), calendar_type,
                    lunar_year, lunar_month, lunar_day, 1 if is_leap else 0,
                    remind_time, 1 if remind_enabled else 0,
                ),
            )
            self._conn.commit()
            return int(cur.lastrowid)

    def mark_anniversary_notified(self, anniv_id: int, date_key: str) -> None:
        with self._lock:
            self._conn.execute(
                "UPDATE anniversaries SET last_notified = ? WHERE id = ?", (date_key, anniv_id)
            )
            self._conn.commit()

    def get_anniversary(self, anniv_id: int) -> dict[str, Any] | None:
        with self._lock:
            row = self._conn.execute(
                "SELECT * FROM anniversaries WHERE id = ?", (anniv_id,)
            ).fetchone()
        return dict(row) if row else None

    def list_anniversaries(self, creator: str | None = None) -> list[dict[str, Any]]:
        sql = "SELECT * FROM anniversaries"
        params: tuple[Any, ...] = ()
        if creator is not None:
            sql += " WHERE creator = ?"
            params = (creator,)
        sql += " ORDER BY id DESC"
        with self._lock:
            rows = self._conn.execute(sql, params).fetchall()
        return [dict(r) for r in rows]

    def delete_anniversary(self, anniv_id: int, actor: str, is_admin: bool = False) -> bool:
        with self._lock:
            row = self._conn.execute(
                "SELECT creator FROM anniversaries WHERE id = ?", (anniv_id,)
            ).fetchone()
            if not row:
                return False
            if not is_admin and row["creator"] != actor:
                return False
            self._conn.execute("DELETE FROM anniversaries WHERE id = ?", (anniv_id,))
            self._conn.commit()
            return True

    # ---------- 操作日志 ----------

    def add_log(self, actor: str, action: str, detail: str = "") -> None:
        with self._lock:
            self._conn.execute(
                "INSERT INTO audit_logs (ts, actor, action, detail) VALUES (?, ?, ?, ?)",
                (int(time.time()), actor, action, detail[:500]),
            )
            self._conn.commit()

    def list_logs(self, limit: int = 80) -> list[dict[str, Any]]:
        with self._lock:
            rows = self._conn.execute(
                "SELECT * FROM audit_logs ORDER BY id DESC LIMIT ?", (limit,)
            ).fetchall()
        return [dict(r) for r in rows]