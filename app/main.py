"""服务入口：智能机器人长连接 + 提醒调度 + 本地 HTTP 管理接口。"""

from __future__ import annotations

import asyncio
import logging
import signal
import sys
from typing import Any

from aibot import WSClient, WSClientOptions
from aiohttp import web

from .config import Config, load_config
from .h5 import register_h5_routes
from .service import HELP_TEXT, Hub, format_card
from .store import Store
from .wecom_app import WeComApp

log = logging.getLogger("wecom_hub")


class SdkLogger:
    """满足 SDK 的 Logger 协议，把日志并入标准 logging。"""

    def __init__(self) -> None:
        self._log = logging.getLogger("wecom_hub.sdk")

    def debug(self, message: str, *args: Any) -> None:
        self._log.debug(message, *args)

    def info(self, message: str, *args: Any) -> None:
        self._log.info(message, *args)

    def warn(self, message: str, *args: Any) -> None:
        self._log.warning(message, *args)

    def error(self, message: str, *args: Any) -> None:
        self._log.error(message, *args)


def _mask(value: str) -> str:
    if not value:
        return "(未配置)"
    if len(value) <= 8:
        return "*" * len(value)
    return f"{value[:4]}…{value[-4:]}"


def build_http_app(cfg: Config, store: Store, app_client: WeComApp, ws: WSClient) -> web.Application:
    application = web.Application()

    def _check_key(request: web.Request) -> str | None:
        if not cfg.api_key:
            return "未配置 API_KEY，管理接口已禁用"
        key = request.headers.get("X-API-Key", "")
        if key != cfg.api_key:
            return "X-API-Key 不正确"
        return None

    async def healthz(_: web.Request) -> web.Response:
        return web.json_response(
            {
                "ok": True,
                "bot_connected": bool(ws.is_connected),
                "app_ready": cfg.app_ready,
                "pending_reminders": store.count_pending(),
            }
        )

    async def api_broadcast(request: web.Request) -> web.Response:
        err = _check_key(request)
        if err:
            return web.json_response({"ok": False, "error": err}, status=401 if cfg.api_key else 503)
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return web.json_response({"ok": False, "error": "请求体需为 JSON"}, status=400)
        content = str(data.get("content", "")).strip()
        if not content:
            return web.json_response({"ok": False, "error": "缺少 content"}, status=400)
        try:
            msgids = await app_client.send_text("@all", format_card("📢 全员通报", content))
        except Exception as exc:  # noqa: BLE001
            log.exception("HTTP 全员通报失败")
            return web.json_response({"ok": False, "error": str(exc)}, status=502)
        return web.json_response({"ok": True, "msgids": msgids})

    async def api_send(request: web.Request) -> web.Response:
        err = _check_key(request)
        if err:
            return web.json_response({"ok": False, "error": err}, status=401 if cfg.api_key else 503)
        try:
            data = await request.json()
        except Exception:  # noqa: BLE001
            return web.json_response({"ok": False, "error": "请求体需为 JSON"}, status=400)
        userid = str(data.get("userid", "")).strip()
        content = str(data.get("content", "")).strip()
        if not userid or not content:
            return web.json_response({"ok": False, "error": "需要 userid 和 content"}, status=400)
        try:
            msgids = await app_client.send_text(userid, content)
        except Exception as exc:  # noqa: BLE001
            log.exception("HTTP 单发失败")
            return web.json_response({"ok": False, "error": str(exc)}, status=502)
        return web.json_response({"ok": True, "msgids": msgids})

    async def api_help(_: web.Request) -> web.Response:
        return web.json_response({"help": HELP_TEXT})

    application.router.add_get("/healthz", healthz)
    application.router.add_post("/api/broadcast", api_broadcast)
    application.router.add_post("/api/send", api_send)
    application.router.add_get("/api/help", api_help)
    return application


async def amain() -> None:
    cfg = load_config()
    logging.basicConfig(
        level=getattr(logging, cfg.log_level, logging.INFO),
        format="%(asctime)s %(levelname)s %(name)s: %(message)s",
    )
    logging.getLogger("aiohttp.access").setLevel(logging.WARNING)
    log.info(
        "启动 wecom-hub：corp=%s agent=%s bot=%s app_ready=%s bot_ready=%s tz=%s",
        _mask(cfg.corp_id),
        cfg.agent_id,
        _mask(cfg.bot_id),
        cfg.app_ready,
        cfg.bot_ready,
        cfg.tz,
    )
    if not cfg.bot_ready:
        log.error("缺少 WECOM_BOT_ID / WECOM_BOT_SECRET，无法连接智能机器人长连接")
        sys.exit(2)
    if not cfg.app_ready:
        log.warning("自建应用凭据未配置：提醒与通报将无法发送（请补全 WECOM_AGENT_SECRET 等）")

    store = Store(cfg.db_path)
    app_client = WeComApp(cfg)
    ws = WSClient(
        WSClientOptions(
            bot_id=cfg.bot_id,
            secret=cfg.bot_secret,
            max_reconnect_attempts=-1,
            reconnect_interval=1000,
            heartbeat_interval=30000,
            logger=SdkLogger(),
        )
    )
    hub = Hub(cfg, store, app_client, ws)

    ws.on("authenticated", hub.on_authenticated)
    ws.on("disconnected", hub.on_disconnected)
    ws.on("reconnecting", hub.on_reconnecting)
    ws.on("message.text", hub.on_text)
    ws.on("message.image", hub.on_unsupported)
    ws.on("message.mixed", hub.on_unsupported)
    ws.on("message.voice", hub.on_unsupported)
    ws.on("message.file", hub.on_unsupported)
    ws.on("event.enter_chat", hub.on_enter_chat)

    def _on_error(error: Exception) -> None:
        log.warning("长连接错误：%s", error)

    ws.on("error", _on_error)

    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        try:
            loop.add_signal_handler(sig, stop.set)
        except NotImplementedError:
            pass

    http_app = build_http_app(cfg, store, app_client, ws)
    register_h5_routes(http_app, cfg, hub)
    runner = web.AppRunner(http_app)
    await runner.setup()
    site = web.TCPSite(runner, cfg.http_host, cfg.http_port)
    await site.start()
    log.info("HTTP 管理接口已监听 %s:%s（/healthz）", cfg.http_host, cfg.http_port)

    scheduler_task = asyncio.create_task(hub.scheduler_loop(stop), name="scheduler")
    hub.touch_heartbeat()
    try:
        await ws.connect()
        await stop.wait()
    finally:
        log.info("正在停止服务…")
        stop.set()
        scheduler_task.cancel()
        try:
            await scheduler_task
        except (asyncio.CancelledError, Exception):  # noqa: BLE001
            pass
        try:
            ws.disconnect()
        except Exception:  # noqa: BLE001
            pass
        await app_client.close()
        await hub.close()
        await runner.cleanup()
        store.close()
        log.info("服务已停止")


def main() -> None:
    try:
        asyncio.run(amain())
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()