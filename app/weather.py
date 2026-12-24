"""和风天气：城市查询与天气早报文本。"""

from __future__ import annotations

import asyncio
import logging
from datetime import datetime, timedelta
from typing import Any

import aiohttp

log = logging.getLogger("wecom_hub.weather")

GEO_URL = "https://geoapi.qweather.com/v2/city/lookup"
NOW_URL = "https://devapi.qweather.com/v7/weather/now"
FORECAST_URL = "https://devapi.qweather.com/v7/weather/3d"
AIR_URL = "https://devapi.qweather.com/v7/air/now"
INDICES_URL = "https://devapi.qweather.com/v7/indices/1d"
WARNING_URL = "https://devapi.qweather.com/v7/warning/now"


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


async def fetch_weather_bundle(
    session: aiohttp.ClientSession,
    api_key: str,
    city_id: str,
    city_name: str,
) -> dict[str, Any]:
    """拉取一个城市的天气完整数据：实况 + 3 日预报（必需），空气质量/生活指数/气象预警（可选，失败自动省略）。"""
    if not api_key:
        raise WeatherError("未配置 QWEATHER_API_KEY")
    base_params = {"location": city_id, "key": api_key, "lang": "zh"}

    async def _get(url: str, what: str, extra: dict[str, str] | None = None) -> dict[str, Any]:
        params = dict(base_params)
        if extra:
            params.update(extra)
        try:
            async with session.get(url, params=params, timeout=aiohttp.ClientTimeout(total=15)) as resp:
                data = await resp.json(content_type=None)
        except Exception as exc:  # noqa: BLE001
            raise WeatherError(f"{what}接口请求失败：{exc}") from exc
        _check_code(data, what)
        return data

    async def _optional(coro: Any, what: str) -> dict[str, Any] | None:
        try:
            return await coro
        except Exception as exc:  # noqa: BLE001
            log.warning("获取%s失败（%s），已跳过：%s", what, city_name, exc)
            return None

    now_res, daily_res, air_res, idx_res, warn_res = await asyncio.gather(
        _get(NOW_URL, "实时天气"),
        _get(FORECAST_URL, "天气预报"),
        _optional(_get(AIR_URL, "空气质量"), "空气质量"),
        _optional(_get(INDICES_URL, "生活指数", {"type": "0"}), "生活指数"),
        _optional(_get(WARNING_URL, "气象预警"), "气象预警"),
        return_exceptions=True,
    )
    if isinstance(now_res, Exception):
        raise WeatherError(f"实时天气获取失败：{now_res}") from now_res
    if isinstance(daily_res, Exception):
        raise WeatherError(f"天气预报获取失败：{daily_res}") from daily_res
    now = (now_res or {}).get("now") or {}
    days = (daily_res or {}).get("daily") or []
    if not now or not days:
        raise WeatherError("天气接口返回数据为空")
    air = None if isinstance(air_res, Exception) else air_res
    idx = None if isinstance(idx_res, Exception) else idx_res
    warn = None if isinstance(warn_res, Exception) else warn_res
    warnings = []
    for item in (warn or {}).get("warning") or []:
        status = str(item.get("status") or "").strip().lower()
        if status in ("", "active"):
            warnings.append(item)
    return {
        "now": now,
        "daily": days,
        "air": (air or {}).get("now") or {},
        "indices": (idx or {}).get("daily") or [],
        "warnings": warnings,
    }