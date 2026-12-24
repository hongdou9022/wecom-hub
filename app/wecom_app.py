"""企业微信自建应用 API 客户端：access_token、发送应用消息、读取可见范围通讯录。"""

from __future__ import annotations

import asyncio
import logging
import time
from typing import Any

import aiohttp

from .config import Config

log = logging.getLogger("wecom_hub.wecom_app")

_API_BASE = "https://qyapi.weixin.qq.com/cgi-bin"
_TOKEN_ERRCODES = {40014, 42001, 42007}  # token 失效 / 过期


class WeComApiError(RuntimeError):
    def __init__(self, errcode: int, errmsg: str, api: str) -> None:
        super().__init__(f"企业微信接口 {api} 失败: errcode={errcode} errmsg={errmsg}")
        self.errcode = errcode
        self.errmsg = errmsg
        self.api = api


def chunk_text(content: str, limit_bytes: int = 1800) -> list[str]:
    """按 UTF-8 字节数拆分长文本，尽量在换行处断开。"""
    if len(content.encode("utf-8")) <= limit_bytes:
        return [content]
    chunks: list[str] = []
    buf = ""
    for line in content.splitlines(keepends=True):
        while len((buf + line).encode("utf-8")) > limit_bytes:
            if buf:
                chunks.append(buf)
                buf = ""
                continue
            # 单行超长：按字符截断
            part = ""
            for ch in line:
                if len((part + ch).encode("utf-8")) > limit_bytes:
                    break
                part += ch
            chunks.append(part)
            line = line[len(part):]
        buf += line
    if buf:
        chunks.append(buf)
    return chunks


class WeComApp:
    def __init__(self, cfg: Config) -> None:
        self._cfg = cfg
        self._session: aiohttp.ClientSession | None = None
        self._token: str = ""
        self._token_expire_at: float = 0.0
        self._token_lock = asyncio.Lock()
        self._users_cache: list[dict[str, Any]] = []
        self._users_expire_at: float = 0.0

    @property
    def ready(self) -> bool:
        return self._cfg.app_ready

    async def _get_session(self) -> aiohttp.ClientSession:
        if self._session is None or self._session.closed:
            timeout = aiohttp.ClientTimeout(total=15)
            self._session = aiohttp.ClientSession(timeout=timeout)
        return self._session

    async def close(self) -> None:
        if self._session and not self._session.closed:
            await self._session.close()

    async def _fetch_token(self) -> str:
        session = await self._get_session()
        params = {"corpid": self._cfg.corp_id, "corpsecret": self._cfg.agent_secret}
        async with session.get(f"{_API_BASE}/gettoken", params=params) as resp:
            data = await resp.json(content_type=None)
        errcode = int(data.get("errcode", 0))
        if errcode != 0:
            raise WeComApiError(errcode, str(data.get("errmsg", "")), "gettoken")
        self._token = str(data["access_token"])
        self._token_expire_at = time.time() + max(int(data.get("expires_in", 7200)) - 300, 60)
        log.info("已获取自建应用 access_token（有效期 %ss）", data.get("expires_in"))
        return self._token

    async def get_token(self, force_refresh: bool = False) -> str:
        async with self._token_lock:
            if force_refresh or not self._token or time.time() >= self._token_expire_at:
                return await self._fetch_token()
            return self._token

    async def _post(self, path: str, payload: dict[str, Any]) -> dict[str, Any]:
        last: WeComApiError | None = None
        for attempt in range(2):
            token = await self.get_token(force_refresh=attempt > 0)
            session = await self._get_session()
            async with session.post(
                f"{_API_BASE}/{path}", params={"access_token": token}, json=payload
            ) as resp:
                data = await resp.json(content_type=None)
            errcode = int(data.get("errcode", 0))
            if errcode == 0:
                return data
            last = WeComApiError(errcode, str(data.get("errmsg", "")), path)
            if errcode not in _TOKEN_ERRCODES:
                break
        assert last is not None
        raise last

    async def _send_app_msg(self, touser: str, msgtype: str, field: str, content: str) -> list[str]:
        if not self.ready:
            raise WeComApiError(-1, "未配置自建应用凭据（WECOM_CORP_ID / AGENT_ID / AGENT_SECRET）", "message/send")
        msgids: list[str] = []
        chunks = chunk_text(content)
        for idx, chunk in enumerate(chunks, start=1):
            text = chunk if len(chunks) == 1 else f"（{idx}/{len(chunks)}）\n{chunk}"
            data = await self._post(
                "message/send",
                {
                    "touser": touser,
                    "msgtype": msgtype,
                    "agentid": self._cfg.agent_id,
                    field: {"content": text},
                    "enable_duplicate_check": 0,
                },
            )
            # 企业微信返回的 msgid 是字符串（形如 cpB2Nx...），不能按 int 解析
            msgids.append(str(data.get("msgid", "")))
        return msgids

    async def send_text(self, touser: str, content: str) -> list[str]:
        """发送 text 类型应用消息；微信插件（个人微信）也能正常显示。"""
        return await self._send_app_msg(touser, "text", "text", content)

    async def send_markdown(self, touser: str, content: str) -> list[str]:
        """发送 markdown 类型应用消息；仅在企业微信客户端内完整显示，微信插件会提示不支持。"""
        return await self._send_app_msg(touser, "markdown", "markdown", content)

    async def list_users(self, force_refresh: bool = False) -> list[dict[str, Any]]:
        """读取应用可见范围内的成员（userid、name）。带 10 分钟缓存。"""
        if not self.ready:
            return []
        if not force_refresh and self._users_cache and time.time() < self._users_expire_at:
            return self._users_cache
        token = await self.get_token()
        session = await self._get_session()
        params = {"access_token": token, "department_id": 1, "fetch_child": 1}
        async with session.get(f"{_API_BASE}/user/list", params=params) as resp:
            data = await resp.json(content_type=None)
        errcode = int(data.get("errcode", 0))
        if errcode != 0:
            log.warning("读取通讯录失败: errcode=%s errmsg=%s", errcode, data.get("errmsg"))
            return self._users_cache
        users = [
            {"userid": str(u.get("userid", "")), "name": str(u.get("name", "") or u.get("userid", ""))}
            for u in data.get("userlist", [])
            if u.get("userid")
        ]
        self._users_cache = users
        self._users_expire_at = time.time() + 600
        log.info("已加载可见范围成员 %d 人", len(users))
        return users