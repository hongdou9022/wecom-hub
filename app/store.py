"""SQLite 存储：定时提醒。"""

from __future__ import annotations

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
    sent_at     INTEGER
);
CREATE INDEX IF NOT EXISTS idx_reminders_due ON reminders(status, due_at);
"""


class Store:
    def __init__(self, path: str) -> None:
        Path(path).parent.mkdir(parents=True, exist_ok=True)
        self._lock = threading.Lock()
        self._conn = sqlite3.connect(path, check_same_thread=False)
        self._conn.row_factory = sqlite3.Row
        with self._lock:
            self._conn.executescript(_SCHEMA)
            self._conn.commit()

    def close(self) -> None:
        with self._lock:
            self._conn.close()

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
                    chattype, chatid, status, retries, created_at)
                   VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?)""",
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

    def list_pending(self, creator: str | None = None, limit: int = 30) -> list[dict[str, Any]]:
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

    def count_pending(self) -> int:
        with self._lock:
            row = self._conn.execute(
                "SELECT COUNT(*) AS n FROM reminders WHERE status = 'pending'"
            ).fetchone()
        return int(row["n"])

    def cancel_reminder(self, reminder_id: int, actor: str, is_admin: bool = False) -> bool:
        with self._lock:
            row = self._conn.execute(
                "SELECT creator, status FROM reminders WHERE id = ?", (reminder_id,)
            ).fetchone()
            if not row or row["status"] != "pending":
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