"""和风天气：城市查询与天气早报文本。"""

from __future__ import annotations

import logging
from datetime import datetime, timedelta
from typing import Any

import aiohttp

log = logging.getLogger("wecom_hub.weather")

GEO_URL = "https://geoapi.qweather.com/v2/city/lookup"
NOW_URL = "https://devapi.qweather.com/v7/weather/now"
FORECAST_URL = "https://devapi.qweather.com/v7/weather/3d"


class WeatherError(RuntimeError):
    """天气接口调用失败。"""


def next_daily_at(now: datetime, hhmm: str) -> datetime:
    """给定 HH:MM，返回晚于 now 的下一次触发时间。"""
    hour, minute = [int(x) for x in hhmm.split(":")[:2]]
    target = now.replace(hour=hour, minute=minute, second=0, microsecond=0)
    if target <= now:
        target = target + timedelta(days=1)
    return target


def _check_code(data: dict[str, Any], what: str) -> None:
    code = str(data.get("code", ""))
    if code != "200":
        raise WeatherError(f"{what}接口返回 code={code}")


async def lookup_city(session: aiohttp.ClientSession, api_key: str, keyword: str) -> tuple[str, str]:
    """按城市名/城市ID 查询和风天气城市，返回 (id, 名称)。"""
    keyword = keyword.strip()
    if not keyword:
        raise WeatherError("城市不能为空")
    params = {"location": keyword, "key": api_key, "number": "1", "lang": "zh"}
    try:
        async with session.get(GEO_URL, params=params, timeout=aiohttp.ClientTimeout(total=15)) as resp:
            data = await resp.json(content_type=None)
    except Exception as exc:  # noqa: BLE001
        raise WeatherError(f"城市查询失败：{exc}") from exc
    if str(data.get("code")) == "404":
        raise WeatherError(f"找不到城市「{keyword}」")
    _check_code(data, "城市查询")
    locs = data.get("location") or []
    if not locs:
        raise WeatherError(f"找不到城市「{keyword}」")
    loc = locs[0]
    city_id = str(loc.get("id", ""))
    name = str(loc.get("name") or keyword)
    adm2 = str(loc.get("adm2") or "")
    adm1 = str(loc.get("adm1") or "")
    # 区县：name=朝阳, adm2=北京, adm1=北京市；城市：name=北京, adm2=北京, adm1=北京市
    if adm2 and adm2 != name:
        display = f"{adm2}·{name}"
    elif adm1 and adm1 != name:
        display = f"{name}（{adm1}）"
    else:
        display = name
    if not city_id:
        raise WeatherError("城市查询结果缺少城市ID")
    return city_id, display


async def fetch_weather_text(
    session: aiohttp.ClientSession,
    api_key: str,
    city_id: str,
    city_name: str,
    *,
    with_heading: bool = True,
    with_footer: bool = True,
) -> str:
    """拉取实时 + 今日预报，拼成天气文本。"""
    if not api_key:
        raise WeatherError("未配置 QWEATHER_API_KEY")
    params = {"location": city_id, "key": api_key, "lang": "zh"}
    try:
        async with session.get(NOW_URL, params=params, timeout=aiohttp.ClientTimeout(total=15)) as resp:
            now_data = await resp.json(content_type=None)
        async with session.get(FORECAST_URL, params=params, timeout=aiohttp.ClientTimeout(total=15)) as resp:
            daily_data = await resp.json(content_type=None)
    except Exception as exc:  # noqa: BLE001
        raise WeatherError(f"天气接口请求失败：{exc}") from exc
    _check_code(now_data, "实时天气")
    _check_code(daily_data, "天气预报")
    now = now_data.get("now") or {}
    days = daily_data.get("daily") or []
    if not now or not days:
        raise WeatherError("天气接口返回数据为空")
    today = days[0]

    def _s(v: Any, default: str = "?") -> str:
        s = str(v).strip() if v is not None else ""
        return s if s else default

    lines: list[str] = []
    if with_heading:
        lines.append(f"☀️ 天气早报 · {city_name}")
    lines.append(
        f"现在 {_s(now.get('text'))} {_s(now.get('temp'))}℃（体感 {_s(now.get('feelsLike'))}℃）"
    )
    lines.append(
        f"今天 {_s(today.get('textDay'))} {_s(today.get('tempMin'))}~{_s(today.get('tempMax'))}℃ · "
        f"{_s(today.get('windDirDay'))}{_s(today.get('windScaleDay'))}级"
    )
    extra = f"湿度 {_s(now.get('humidity'))}%"
    sunrise = _s(today.get("sunrise"), "")
    sunset = _s(today.get("sunset"), "")
    if sunrise and sunset:
        # 旧版接口返回 "07:33"，部分返回带日期前缀 "2026-12-24T07:33+08:00"
        if len(sunrise) >= 16 and "T" in sunrise:
            sunrise = sunrise[11:16]
        if len(sunset) >= 16 and "T" in sunset:
            sunset = sunset[11:16]
        extra += f" · 日出 {sunrise} / 日落 {sunset}"
    lines.append(extra)
    if with_footer:
        lines.append("—— 小云助手")
    return "\n".join(lines)