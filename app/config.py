"""环境变量配置加载。"""

from __future__ import annotations

import os
from dataclasses import dataclass, field


def _split_ids(value: str) -> tuple[str, ...]:
    return tuple(item.strip() for item in value.replace("，", ",").split(",") if item.strip())


def _as_bool(value: str, default: bool = False) -> bool:
    if value is None or value.strip() == "":
        return default
    return value.strip().lower() in {"1", "true", "yes", "on", "y"}


@dataclass(frozen=True)
class Config:
    # 自建应用（负责主动推送：全员通报、指定成员提醒）
    corp_id: str = ""
    agent_id: int = 0
    agent_secret: str = ""

    # 智能机器人（长连接，负责对话应答与接收指令）
    bot_id: str = ""
    bot_secret: str = ""

    # 行为配置
    tz: str = "Asia/Shanghai"
    db_path: str = "/data/wecom-hub.db"
    faq_path: str = "/data/faq.json"
    admin_userids: tuple[str, ...] = field(default_factory=tuple)
    allow_all_broadcast: bool = True
    notify_creator: bool = True
    http_host: str = "0.0.0.0"
    http_port: int = 8080
    api_key: str = ""
    h5_admin_pin: str = ""
    h5_session_secret: str = ""
    # 可选：OpenAI 兼容大模型接口，用于机器人的自由问答
    llm_api_base: str = ""
    llm_api_key: str = ""
    llm_model: str = ""
    llm_system_prompt: str = "你是家庭群里的助手“小云”，回答简洁、友好，用中文。"
    log_level: str = "INFO"

    @property
    def app_ready(self) -> bool:
        return bool(self.corp_id and self.agent_id and self.agent_secret)

    @property
    def bot_ready(self) -> bool:
        return bool(self.bot_id and self.bot_secret)

    @property
    def llm_ready(self) -> bool:
        return bool(self.llm_api_base and self.llm_api_key and self.llm_model)


def load_config(environ: dict[str, str] | None = None) -> Config:
    env = os.environ if environ is None else environ
    return Config(
        corp_id=env.get("WECOM_CORP_ID", "").strip(),
        agent_id=int(env.get("WECOM_AGENT_ID", "0") or 0),
        agent_secret=env.get("WECOM_AGENT_SECRET", "").strip(),
        bot_id=env.get("WECOM_BOT_ID", "").strip(),
        bot_secret=env.get("WECOM_BOT_SECRET", "").strip(),
        tz=env.get("TZ", "Asia/Shanghai").strip() or "Asia/Shanghai",
        db_path=env.get("DB_PATH", "/data/wecom-hub.db").strip(),
        faq_path=env.get("FAQ_PATH", "/data/faq.json").strip(),
        admin_userids=_split_ids(env.get("ADMIN_USERIDS", "")),
        allow_all_broadcast=_as_bool(env.get("ALLOW_ALL_BROADCAST"), True),
        notify_creator=_as_bool(env.get("NOTIFY_CREATOR"), True),
        http_host=env.get("HTTP_HOST", "0.0.0.0").strip() or "0.0.0.0",
        http_port=int(env.get("HTTP_PORT", "8080") or 8080),
        api_key=env.get("API_KEY", "").strip(),
        h5_admin_pin=env.get("H5_ADMIN_PIN", "").strip(),
        h5_session_secret=env.get("H5_SESSION_SECRET", "").strip(),
        llm_api_base=env.get("LLM_API_BASE", "").strip().rstrip("/"),
        llm_api_key=env.get("LLM_API_KEY", "").strip(),
        llm_model=env.get("LLM_MODEL", "").strip(),
        llm_system_prompt=env.get("LLM_SYSTEM_PROMPT", "你是家庭群里的助手“小云”，回答简洁、友好，用中文。").strip(),
        log_level=env.get("LOG_LEVEL", "INFO").strip().upper() or "INFO",
    )