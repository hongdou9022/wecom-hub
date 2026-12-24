# wecom-hub（小云助手）

基于**企业微信智能机器人（WebSocket 长连接）** + **企业微信自建应用消息**的家庭/小团队通知与提醒服务：

- 📢 **全员通报**：在机器人单聊或内部群 `@小云助手 通知 …`，调用自建应用 `message/send` 推给 `@all`
- ⏰ **定时提醒指定成员**：`@小云助手 提醒 张三 明天 9:00 交房租`，到点用自建应用消息推给张三（没和机器人聊过天也能收到）
- 💬 **对话应答**：帮助、我是谁、提醒列表、取消提醒，以及 `/data/faq.json` 关键词自动回复
- 🔌 **本地 HTTP 接口**：`/healthz`、`/api/broadcast`、`/api/send`（仅绑定 127.0.0.1）
- 🐳 **单容器部署**：不需要公网回调地址、域名、备案或开放入站端口 —— 只需能出站访问企业微信

> 未认证企业微信同样可用：成员上限 100 人（可使用人数），自建应用每天 2 万人次消息额度。

## 架构

```
企业微信用户 ──单聊/群@──▶ 智能机器人（长连接 WSS）
                                 │
                                 ▼
                        wecom-hub 容器（oc）
                     ├─ 指令解析（提醒/通报/帮助）
                     ├─ SQLite 定时表（/data/wecom-hub.db）
                     └─ 到点调用自建应用 API ──▶ message/send ──▶ 指定成员 / @all
```

- 长连接由容器主动外连 `wss://openws.work.weixin.qq.com:443`，**不用公网 IP、不用回调 URL、不用可信 IP**。
- 主动推送走自建应用 `https://qyapi.weixin.qq.com`（出站 443），需要把服务器出口 IP 加入应用的「企业可信 IP」。

## 快速开始（Docker Compose）

```bash
git clone https://github.com/hongdou9022/wecom-hub.git
cd wecom-hub
cp .env.example .env
# 编辑 .env，填入 5 个值（见下表）
docker compose up -d --build
docker compose logs -f
```

启动成功会看到：

```
智能机器人长连接认证成功
已获取自建应用 access_token（有效期 7200s）
已加载可见范围成员 N 人
```

### 环境变量

| 变量 | 必填 | 说明 |
|---|---|---|
| `WECOM_CORP_ID` | ✅ | 企业 ID：管理后台 → 我的企业 → 企业信息 → 企业ID |
| `WECOM_AGENT_ID` | ✅ | 自建应用 AgentId（应用详情页） |
| `WECOM_AGENT_SECRET` | ✅ | 自建应用 Secret（应用详情页 → 查看） |
| `WECOM_BOT_ID` | ✅ | 智能机器人 Bot ID（智能专区 → 智能机器人 → API 模式 → 长连接） |
| `WECOM_BOT_SECRET` | ✅ | 智能机器人 Secret（同页面获取） |
| `TZ` | | 默认 `Asia/Shanghai` |
| `ALLOW_ALL_BROADCAST` | | 默认 `true`：所有人都能发「通知/公告」；设为 `false` 则只有 `ADMIN_USERIDS` 能发 |
| `ADMIN_USERIDS` | | 管理员 userid 列表（英文逗号分隔），可查看全部提醒、取消任意提醒 |
| `NOTIFY_CREATOR` | | 默认 `true`：提醒发给别人后，机器人单聊回执给创建者 |
| `API_KEY` | | 不填则 `/api/*` 管理接口禁用；填了后请求头带 `X-API-Key` |
| `FAQ_PATH` | | 默认 `/data/faq.json`，关键词自动回复配置，格式见 `examples/faq.json` |

### 企业微信后台要做的配置

1. **自建应用**：应用管理 → 自建 → 应用详情 → 企业可信 IP 填服务器出口 IP（如 oc：`129.154.61.212`），多个用 `;` 分隔。
2. **智能机器人**：智能专区 → 智能机器人 → 新建 → **API 模式** → **使用长连接**，复制 Bot ID 和 Secret；「使用方式」选多人使用，可使用成员选全员。
3. **微信插件**（可选，让家人不装企业微信也能收到自建应用消息）：我的企业 → 微信插件 → 生成邀请二维码；确保勾选「允许成员在微信插件中接收和回复聊天消息」。
4. 把机器人拉进群（内部群）或让成员在「通讯录 → 智能机器人」里找到它发起单聊。

> 同一个机器人同一时间只能有一条长连接，请保持**单实例**运行（`docker compose` 默认 1 个副本即可）。

## 机器人指令

| 指令 | 示例 | 说明 |
|---|---|---|
| 提醒 | `提醒 张三 明天 9:00 交房租` | 到点给张三发应用消息 |
| 提醒（多种时间） | `提醒 张三 10分钟后 喝水`、`提醒 张三 12月25日 09:00 开会`、`提醒 张三 2026-12-25 09:00 开会`、`提醒 张三 每天 8:00 吃药` | 支持今天/明天/后天、日期、相对时间、每天 |
| 提醒自己 | `提醒 明天 9:00 交房租` / `提醒 我 明天 9:00 开会` | 不写对象即提醒自己 |
| 提醒列表 | `提醒列表` | 列出待提醒事项（管理员可看全部） |
| 取消提醒 | `取消提醒 3` | 只能取消自己创建的 |
| 全员通报 | `通知 明天上午停水，请提前储水` | 别名：广播 / 通报 / 全员 / 公告 |
| 其他 | `帮助`、`我是谁`、`ping` | |
| 关键词应答 | 见 `examples/faq.json` | 子串匹配，命中即回复 |

时间写法支持：`今天/明天/后天 HH:MM`、`HH:MM`（已过则明天）、`HH:MM`/`H点`、`M月D日 HH:MM`、`YYYY-MM-DD HH:MM`、`N分钟后/小时后/天后`、`半小时后`、`每天 HH:MM`；支持 `上午/下午/晚上` 修饰。

## 运维

```bash
docker compose logs -f --tail=200       # 日志
docker compose restart                  # 重启
docker compose pull && docker compose up -d --build   # 更新
curl -s http://127.0.0.1:18080/healthz  # 健康检查（宿主机）

# 手动全员通报 / 给指定成员发消息（需配置 API_KEY）
curl -s -X POST http://127.0.0.1:18080/api/broadcast \
  -H "X-API-Key: $API_KEY" -H "Content-Type: application/json" \
  -d '{"content":"明天上午 9 点停水"}'
curl -s -X POST http://127.0.0.1:18080/api/send \
  -H "X-API-Key: $API_KEY" -H "Content-Type: application/json" \
  -d '{"userid":"zhangsan","content":"**提醒**：记得带钥匙"}'
```

数据存放在 Docker 命名卷 `wecom_hub_data`（SQLite `/data/wecom-hub.db`），备份：

```bash
docker run --rm -v wecom-hub_wecom_hub_data:/data -v "$PWD":/backup alpine \
  tar czf /backup/wecom-hub-data-$(date +%F).tar.gz -C /data .
```

## 本地开发

```bash
python -m venv .venv
. .venv/bin/activate    # Windows: .venv\Scripts\activate
pip install -r requirements.txt pytest
python -m pytest -q
cp .env.example .env    # 填凭据后
python -m app.main
```

## 限制与注意事项

- 未认证企业微信：可使用成员 100 人、通讯录 1000 人；自建应用每天最多 `100 × 200 = 20000` 人次消息；同一成员 30 条/分钟。
- 智能机器人长连接：单会话 30 条/分钟、1000 条/小时；同一机器人仅允许一条有效长连接。
- 全员通报走自建应用 `touser=@all`；提醒走 `touser=<userid>`。应用消息使用 **text** 类型发送（兼容**微信插件**：未安装企业微信的成员在个人微信里也能正常阅读）；`markdown` 类型在微信插件里会显示“暂不支持此消息类型”。
- 智能机器人（单聊/群 @ 的对话应答与指令）需要成员在企业微信客户端里使用；微信插件只能接收自建应用消息（通报、提醒），收不到机器人会话回复。
- 未认证企业微信接口政策可能变化，如后续受限请完成企业认证。
- 本项目不存储企业微信凭据到数据库，所有密钥仅来自环境变量。

## License

MIT