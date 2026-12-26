# wecom-hub（小云助手）

基于**企业微信智能机器人（WebSocket 长连接）** + **企业微信自建应用消息**的家庭/小团队通知与提醒服务：

- 📢 **全员通报**：在机器人单聊或内部群 `@小云助手 通知 …`，也可以直接在 **H5 家庭面板** 里点「📢 全员通知」；**支持立即发送，也支持带时间定时发送**（如 `通知 明天 9:00 停水`），调用自建应用 `message/send` 推给 `@all`，并自动带上发送人姓名
- 📤 **即时发送**：H5 首页「立即发送」大按钮，或机器人 `发 张三 今晚不回家吃饭`，马上送达不等时间
- ⏰ **定时提醒指定成员**：`@小云助手 提醒 张三 明天 9:00 交房租`，或在 **H5 面板** 选人、选时间、填内容；支持**每天 / 每周 / 每月 / 工作日**重复，对象可选**全员**；到点用自建应用消息推给目标（没和机器人聊过天也能收到），并带上创建者姓名
- ✏️ **提醒管理**：H5 可对未发送提醒进行**编辑、稍后（10 分钟 / 1 小时 / 明天 9 点）、暂停 / 恢复周期提醒、取消**；机器人支持 `稍后 10分钟`、`暂停提醒 3`、`恢复提醒 3`
- ✅ **确认回执与催办**：发给个人的提醒附带 **5 位短码确认链接**（`/c/{token}`，免登录）；超过 `CONFIRM_NAG_MINUTES` 未确认自动催办，超过 `CONFIRM_ESCALATE_MINUTES` 通知创建者
- 📝 **共享待办**：全家共享清单，可指派成员、写日期和提醒时间、勾选完成；到点提醒：有指派推给被指派人并抄送创建者，未指派推给创建者（只填日期不填时间不推送）；机器人 `待办 买菜`、`待办列表`、`完成 1`、`删除待办 1`
- 🧩 **常用模板**：内置停水通知 / 聚餐改时间 / 接孩子 / 吃药提醒 / 交房租模板，点一下填入；可「存为模板」和管理删除
- 🌤 **和风天气推送**：管理员在 H5 配置**多个城市/区县**（如 北京、朝阳区、上海）和**多个每天发送时间**，可开关；到点合并成一条向全员推送**标准版天气卡片**：气象预警（有则置顶）、完整实况（体感/风力/湿度/能见度）、空气质量 AQI 与首要污染物、今天/明天预报、日出日落与紫外线、4 项生活指数（穿衣/感冒/洗车/空气扩散）；空气质量、生活指数、预警接口失败时自动省略对应板块。也能在 H5 点「立即发送一次」，或机器人发 `天气` 查看当前城市天气（配置 `QWEATHER_API_KEY` 后可用）
- 🎂 **纪念日（个人）**：记录自己的生日、结婚纪念日等（名称 / 类型 / 公历或农历年月日 / 备注）；勾选**农历**时直接按年月日填农历日期（如 1990-01-01 即农历 1990 年正月初一），以后每年到对应农历月日重复提醒（闰月可选，无闰月年份退回平月）；**只在自己的列表和日历中显示，当天按设置的推送时间只推送给创建者本人**（可关闭）；按最近一次到来排序，显示「还有 N 天 / 就是今天」和「N 周年 / N 岁生日」
- 📅 **日历视图**：按月查看提醒、待办与纪念日（圆点区分），点日期看当天事项
- 💬 **纯文本卡片排版**：所有企微/微信插件消息统一用分隔线 + 标题 + 正文 + 落款的纯文本卡片，不依赖 markdown；H5 的确认/输入弹窗为自研弹窗（不使用浏览器原生 confirm/prompt）
- 🗂 **操作日志**：管理员可查看发送、创建、修改、暂停、取消、待办、模板、改码等操作记录
- 💬 **对话应答**：帮助、我是谁、提醒列表、取消提醒、`/data/faq.json` 关键词自动回复
- 📱 **H5 家庭面板**：手机浏览器 / 微信内打开即可用；**轻卡片流 + 首页大按钮**设计；每位成员有**独立登录码**（PBKDF2 加盐存储），提醒 / 历史 / 待办按权限隔离，管理员可查看全部
- 🔌 **本地 HTTP 接口**：`/healthz`、`/api/broadcast`、`/api/send`（仅绑定 127.0.0.1）
- 🐳 **单容器部署（Go 版）**：Go 1.26 编写（静态编译 + 内置 SQLite），Docker 多阶段构建产出轻量镜像（distroless static，非 root 运行）；GitHub Actions 自动测试、构建并推送 `ghcr.io/hongdou9022/wecom-hub`，服务器只负责拉镜像运行；不需要公网回调地址、域名备案或开放入站端口 —— 只需能出站访问企业微信、和风天气与微信接口

> 未认证企业微信同样可用：成员上限 100 人（可使用人数），自建应用每天 2 万人次消息额度。

## 架构

```
企业微信用户 ──单聊/群@──▶ 智能机器人（长连接 WSS）
                                 │
                                 ▼
                        wecom-hub 容器（如 oc2）
                     ├─ 指令解析（提醒/通报/帮助）
                     ├─ SQLite 定时表（/data/wecom-hub.db）
                     └─ 到点调用自建应用 API ──▶ message/send ──▶ 指定成员 / @all
```

- 长连接由容器主动外连 `wss://openws.work.weixin.qq.com:443`，**不用公网 IP、不用回调 URL、不用可信 IP**。
- 主动推送走自建应用 `https://qyapi.weixin.qq.com`（出站 443），需要把服务器出口 IP 加入应用的「企业可信 IP」。
- 微信测试公众号（接口测试号）只提供**自定义菜单入口**，点击后走网页授权（`snsapi_base` 静默授权）自动登录 H5 面板；首次需在登录页输入一次个人登录码完成微信绑定；通知仍走企业微信，不依赖公众号模板消息，也不需要配置服务器回调 URL。

## 快速开始（Docker Compose，预编译镜像）

镜像由 GitHub Actions 在 `push main` 时自动测试、构建并推送到 GHCR（`:latest`）；`push go-rewrite` 分支同样运行测试并推送 `:go-test` 验证镜像，不影响线上 `:latest`。

```bash
curl -fsSLO https://raw.githubusercontent.com/hongdou9022/wecom-hub/main/docker-compose.yml
curl -fsSLO https://raw.githubusercontent.com/hongdou9022/wecom-hub/main/.env.example
mv .env.example .env && vi .env     # 填凭据与 H5_ADMIN_PIN
docker compose pull && docker compose up -d
docker compose logs -f
```

也可以克隆仓库后 `docker compose up -d`（同样走 GHCR 镜像，不本地构建）：

```bash
git clone https://github.com/hongdou9022/wecom-hub.git
cd wecom-hub
cp .env.example .env
docker compose up -d
```

本地开发想自己构建：`docker build -t wecom-hub:local .`（compose 里把 image 改成 `wecom-hub:local`）。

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
| `ADMIN_USERIDS` | | 管理员 userid 列表（英文逗号分隔）：可查看全部提醒与历史、取消任意提醒、在 H5「成员」页重置登录码、不受 `ALLOW_ALL_BROADCAST` 限制 |
| `NOTIFY_CREATOR` | | 默认 `true`：提醒发给别人后，给创建者发一条「提醒已送达」应用消息 |
| `API_KEY` | | 不填则 `/api/*` 管理接口禁用；填了后请求头带 `X-API-Key`；同时用于派生 H5 Cookie 签名密钥 |
| `H5_ADMIN_PIN` | | 管理员的 H5 初始登录码（4–8 位数字，建议 6 位）；不填则首次启动自动生成并打印在日志中 |
| `H5_SESSION_SECRET` | | 可选，Cookie 签名密钥；不填则用 `API_KEY` 派生 |
| `H5_BASE_URL` | | 面板对外地址（如 `https://xyzs.862863.xyz`），用于生成提醒里的确认链接 `/c/{token}` |
| `CONFIRM_NAG_MINUTES` | | 默认 `30`：个人提醒发出后多少分钟未确认自动催办一次 |
| `CONFIRM_ESCALATE_MINUTES` | | 默认 `60`：仍未确认则通过机器人通知创建者 |
| `QWEATHER_API_KEY` | | 和风天气 API Key（可选）；不填则天气早报不可用 |
| `QWEATHER_CITY` / `QWEATHER_CITY_NAME` | | 默认 `101010100` / `北京`；仅首次初始化用，之后以 H5 管理员设置的多城市列表为准（支持区县，保存时自动查询城市 ID） |
| `WEATHER_TIMES` / `WEATHER_TIME` / `WEATHER_ENABLED` | | 首次初始化的发送时间（如 `07:30,21:00`，默认 `07:30`）与开关（默认 `false`）；之后以 H5 管理员设置为准 |
| `FAQ_PATH` | | 默认 `/data/faq.json`，关键词自动回复配置，格式见 `examples/faq.json` |
| `WXMP_APPID` / `WXMP_APPSECRET` | | 微信测试公众号（接口测试号）的 AppID / AppSecret；仅用于同步自定义菜单入口，留空则跳过 |
| `WXMP_MENU_URL` | | 菜单 `view` 打开的地址；不填默认 `H5_BASE_URL + /wx/oauth`（网页授权自动登录入口） |
| `WXMP_MENU_NAME` | | 菜单名称，默认 `小云助手`（最多 4 个汉字，微信限制） |
| `WXMP_MENU_FORCE` | | 默认 `false`；菜单内容未变时启动自动跳过同步，设为 `true` 强制重新创建一次 |

### 企业微信后台要做的配置

1. **自建应用**：应用管理 → 自建 → 应用详情 → 企业可信 IP 填服务器出口 IP（如 oc2：`146.56.103.121`），多个用 `;` 分隔。
2. **智能机器人**：智能专区 → 智能机器人 → 新建 → **API 模式** → **使用长连接**，复制 Bot ID 和 Secret；「使用方式」选多人使用，可使用成员选全员。
3. **微信插件**（可选，让家人不装企业微信也能收到自建应用消息）：我的企业 → 微信插件 → 生成邀请二维码；确保勾选「允许成员在微信插件中接收和回复聊天消息」。
4. 把机器人拉进群（内部群）或让成员在「通讯录 → 智能机器人」里找到它发起单聊。

> 同一个机器人同一时间只能有一条长连接，请保持**单实例**运行（`docker compose` 默认 1 个副本即可）。

### 微信测试公众号入口（可选）

如果想让家人直接在自己的微信里点菜单打开小云助手 H5 面板：

1. 打开微信公众平台「接口测试号申请」页面，扫码获得测试号 `appid` 和 `appsecret`，填入 `.env` 的 `WXMP_APPID` / `WXMP_APPSECRET`（`WXMP_MENU_URL` 默认用 `H5_BASE_URL + /wx/oauth`）。
2. 在测试号管理页面找到「网页授权域名」配置（网页服务 / 网页帐号 → 网页授权获取用户基本信息），填写 H5 域名（只填域名，不带 `https://` 和路径，如 `your.h5.domain`），否则微信会报 `redirect_uri 域名与后台配置不一致`（错误码 10003）。「接口配置信息」和「JS 接口安全域名」仍然不用填。
3. 容器启动后会自动调用 `/cgi-bin/menu/create` 创建菜单：底部一个「小云助手」菜单，类型 `view`，指向 `/wx/oauth`。点击后走微信静默网页授权（`snsapi_base`，只获取 openid）：
   - 已绑定微信的成员：直接自动登录并进入面板，无需再输登录码；
   - 首次打开或尚未绑定：跳到登录页选择「我是谁」并输入个人登录码，登录成功后自动把该微信绑定到该成员，下次点击菜单即自动登录；
   - 如果浏览器里已经登录了 H5，再走授权会直接把当前微信绑定到已登录成员；
   - 管理员可在「成员」页看到「已绑微信」标记并点「解绑微信」，解绑后该微信下次打开会重新要求输入登录码绑定。
4. 在测试号后台让需要使用的家人扫码关注测试号，即可在公众号会话底部看到菜单。
5. 需要重新创建菜单（例如修改了菜单名或地址）时，菜单签名变化会自动同步；怀疑被微信侧覆盖时可设 `WXMP_MENU_FORCE=true` 重启一次，再改回 `false`。
6. 测试公众号仅作为 H5 入口：**所有通知、提醒仍通过企业微信机器人/自建应用发出**；测试号不需要配置服务器 URL/Token，也不处理用户发来的消息。未配置 `WXMP_*` 时自动登录禁用，菜单/授权入口退回普通登录页，不影响原有运行。

## H5 家庭面板

同一容器同时提供 H5 面板和后端接口，Caddy/Nginx 把域名反代到 `127.0.0.1:18080` 即可（如 `xyzs.862863.xyz`）：

- `/`：手机端单页，采用「轻卡片流 + 首页大按钮」布局，六个页签：**发送 / 待办 / 日历 / 纪念日 / 记录 / 成员**（成员页仅管理员）；无外部 CDN 依赖
- **首页大按钮**：📤 立即发送（选人 / 全员，马上送达）、✅ 记待办
- **发送页**：提醒 / 全员通知 切换、立即 / 定时 切换、对象（含全员）、时间、重复（不重复/每天/每周/每月/工作日）；常用模板一键填入；待提醒卡片支持「稍后 / 编辑 / 暂停 / 恢复 / 取消」
- **待办页**：共享待办清单，可指派成员、设日期与提醒时间、勾选完成、删除；日期+时间到点后按指派情况推送提醒
- **日历页**：月历当日事项与圆点标记（蓝=提醒 / 橙=待办 / 粉=纪念日）；纪念日只显示自己的，管理员可查看全部成员的提醒
- **纪念日页**：添加 / 删除自己的纪念日（生日、结婚纪念日、其他），填**年 / 月 / 日**，勾选「农历」则直接按农历日期理解（闰月按需勾选），设置**当天推送时间与开关**，提醒只发给自己；按倒计时排序，今天的会高亮
- **记录页**：提醒发送/确认/取消记录 + 管理员可看操作日志
- **成员页（管理员）**：每位成员独立登录码（PBKDF2-SHA256，连续输错 5 次锁定 15 分钟）；可随机生成或自定义登录码；**自己改码**在右上角「改登录码」；天气推送设置（开关、多城市/区县、多时间、立即发送一次）
- **独立账号**：下拉选「我是谁」+ 输入个人登录码；提醒列表、历史、待办按权限隔离
- 公开接口：`GET /c/{token}` 确认回执页（免登录，一次性）
- `/h5/api/members`：成员下拉（姓名 + userid）
- `POST /h5/api/login`：`{userid, pin}` → 写入 HttpOnly 签名 Cookie（30 天，`SameSite=Lax`，HTTPS 下 `Secure`）
- `GET /h5/api/reminders[?all=1]`（pending + paused；`all=1` 仅管理员生效）、`POST /h5/api/reminders`（`{target_userid, due:"2026-12-25T09:00", content, repeat:"daily|weekly|monthly|workdays|"}`，`target_userid` 可为 `@all`）、`POST /h5/api/reminders/{id}`（编辑）、`DELETE /h5/api/reminders/{id}`、`POST /h5/api/reminders/{id}/snooze`（`{minutes}`）、`/pause`、`/resume`
- `POST /h5/api/send`：立即发送 `{target_userid: "<userid>|@all", content}`；`POST /h5/api/broadcast`：全员通报兼容接口
- `GET /h5/api/history[?all=1]`：最近已发送 / 已取消 / 已确认记录
- 待办：`GET/POST /h5/api/todos`（`POST` 支持 `title`、`assignee_userid`、`due_date:"YYYY-MM-DD"`、`remind_time:"09:00"`；设提醒时间必须同时有日期）、`POST /h5/api/todos/{id}/toggle`、`DELETE /h5/api/todos/{id}`
- 模板：`GET/POST /h5/api/templates`、`DELETE /h5/api/templates/{id}`
- 日历：`GET /h5/api/calendar?month=YYYY-MM[&all=1]`
- 操作日志：`GET /h5/api/logs`（仅管理员）
- 纪念日：`GET/POST /h5/api/anniversaries`、`DELETE /h5/api/anniversaries/{id}`（只返回当前用户自己的纪念日；`POST` 支持 `calendar_type:"solar|lunar"`，`date:"YYYY-MM-DD"` 在农历模式下直接按农历年月日解释，`is_leap:true/false` 表示闰月，`remind_time:"09:00"`、`remind_enabled:true`；推送只发给创建者）
- 天气：`GET /h5/api/weather`、`POST /h5/api/admin/weather`（仅管理员，`{enabled, times:["07:30","21:00"], cities:["北京","朝阳区"]}`）、`POST /h5/api/admin/weather/send`（仅管理员，立即向全员发送一次当前天气）
- `GET /h5/api/admin/users`、`POST /h5/api/admin/users/{userid}/pin`：管理员查看成员登录码状态、随机生成或自定义登录码（`{pin:"1234"}` 自定义，`{}` 随机；仅管理员）
- `POST /h5/api/me/pin`：修改自己的登录码（`{old_pin, new_pin}`，需已登录）

> 注：H5 页面放在未备案域名上，在微信内置浏览器里也能正常打开（只是不能作为小程序 request 合法域名）。
> 企业微信侧使用长连接，不需要回调 URL；`qywx.862863.xyz` 可反代到同一面板，作为企业微信内打开的应用主页。

## 机器人指令

| 指令 | 示例 | 说明 |
|---|---|---|
| 提醒 | `提醒 张三 明天 9:00 交房租` | 到点给张三发应用消息 |
| 提醒（多种时间） | `提醒 张三 10分钟后 喝水`、`提醒 张三 12月25日 09:00 开会`、`提醒 张三 2026-12-25 09:00 开会` | 支持今天/明天/后天、日期、相对时间 |
| 重复提醒 | `提醒 张三 每天 8:00 吃药`、`每周 9:00 开周会`、`每月 9:00 交房租`、`工作日 8:30 打卡` | 每次发送后自动排下一次；工作日遇周末顺延到周一 |
| 提醒全员 | `提醒 全员 明天 9:00 大扫除` | 对象写 全员 / 所有人 / 大家 / 全体 / 全部 |
| 提醒自己 | `提醒 明天 9:00 交房租` / `提醒 我 明天 9:00 开会` | 不写对象即提醒自己 |
| 提醒列表 | `提醒列表` | 列出待提醒事项（管理员可看全部） |
| 取消提醒 | `取消提醒 3` | 只能取消自己创建的（管理员可取消任意） |
| 暂停/恢复周期 | `暂停提醒 3`、`恢复提醒 3` | 仅对重复提醒生效 |
| 稍后提醒 | `稍后 10分钟` / `稍后 1小时` | 针对最近一条发给自己的已发送提醒 |
| 立即发送 | `发 张三 今晚不回家吃饭` | 别名：发给 / 告诉 / 发消息 |
| 全员通报（立即） | `通知 明天上午停水，请提前储水` | 别名：广播 / 通报 / 全员 / 公告 |
| 全员通报（定时） | `通知 明天 9:00 停水` | 开头能解析出时间则自动定时，到点推给全员 |
| 共享待办 | `待办 买菜`、`待办 张三 交房租` | 不写对象为全家共享 |
| 待办操作 | `待办列表`、`完成 1`、`删除待办 1` | |
| 其他 | `帮助`、`我是谁`、`ping`、`天气` | `天气` 回复当前配置城市的天气实况 |
| 关键词应答 | 见 `examples/faq.json` | 子串匹配，命中即回复 |

时间写法支持：`今天/明天/后天 HH:MM`、`HH:MM`（已过则明天）、`HH:MM`/`H点`、`M月D日 HH:MM`、`YYYY-MM-DD HH:MM`、`N分钟后/小时后/天后`、`半小时后`、`每天/每周/每月/工作日 HH:MM`；支持 `上午/下午/晚上` 修饰。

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

需要 Go 1.26+（`go.mod` 指定 `go 1.26.8`）：

```bash
go test ./...                                      # 运行全部 Go 测试
go build -o wecom-hub ./cmd/wecom-hub              # 本地编译器
# 或直接构建容器镜像（推荐，与线上一致）
docker build -t wecom-hub:local .
```

本地直接运行时注意默认 `DB_PATH=/data/wecom-hub.db`、`FAQ_PATH=/data/faq.json` 是容器内路径，可临时覆盖：`DB_PATH=./wecom-hub.db FAQ_PATH=./examples/faq.json ./wecom-hub`（仅开发调试用，线上仍以 Docker 容器运行）。

## 限制与注意事项

- 未认证企业微信：可使用成员 100 人、通讯录 1000 人；自建应用每天最多 `100 × 200 = 20000` 人次消息；同一成员 30 条/分钟。
- 智能机器人长连接：单会话 30 条/分钟、1000 条/小时；同一机器人仅允许一条有效长连接。
- 全员通报走自建应用 `touser=@all`；提醒走 `touser=<userid>`。应用消息使用 **text** 类型发送（兼容**微信插件**：未安装企业微信的成员在个人微信里也能正常阅读）；`markdown` 类型在微信插件里会显示“暂不支持此消息类型”。
- 智能机器人（单聊/群 @ 的对话应答与指令）需要成员在企业微信客户端里使用；微信插件只能接收自建应用消息（通报、提醒），收不到机器人会话回复。
- 未认证企业微信接口政策可能变化，如后续受限请完成企业认证。
- 本项目不存储企业微信凭据到数据库，所有密钥仅来自环境变量。

## License

MIT