# mpay 个人码支付系统设计文档

> 技术栈：Go + Gin + GORM（SQLite / MySQL）｜收款监听：安卓 APP（通知栏监听）｜对外协议：兼容 **彩虹易支付 V2（RSA）**，商户直接使用现有 `EpayCore.class.php` SDK 接入，无需改动。

> [!WARNING]
> 个人收款码用于经营性收款，可能违反《中国人民银行关于进一步加强支付结算管理防范电信网络新型违法犯罪有关事项的通知》等规定，存在被风控、冻结收款码的风险。本系统只适合个人或小规模自用（例如个人博客打赏、自有小工具收费）。严禁用于"跑分"、代收或给第三方提供收款。

---

## 1. 原理

码支付（也叫"免签支付"）不经过官方支付接口，核心原理只有一句话：

**每个待支付订单分配一个唯一的「实付金额」。手机 APP 监听到微信/支付宝的到账通知后，把（支付方式，金额）推送给服务端，服务端用这两个值定位到唯一的订单。**

例如有 3 个人同时下单 10.00 元，系统给他们分配的实付金额分别是 10.00、10.01、10.02。收到"微信收款 10.01 元"的推送时，就能确定是第 2 个订单付的款。

---

## 2. 总体架构

```mermaid
flowchart LR
    subgraph Merchant["商户网站"]
        SDK["EpayCore SDK (PHP/Go)"]
        NotifyEP["notify_url"]
    end
    subgraph Server["mpay 服务端 (Gin)"]
        API["易支付 V2 API<br/>/api/pay/*"]
        Cashier["收银台 /pay/:trade_no"]
        MonAPI["监控端接口<br/>/appHeart /appPush"]
        Admin["管理接口 /admin/api/*"]
        OrderSvc["订单服务<br/>金额分配 / 匹配"]
        Notifier["异步通知 Worker"]
        Expirer["过期回收 Worker"]
        DB[("SQLite / MySQL")]
    end
    subgraph Phone["收款手机"]
        WX["微信 / 支付宝"]
        APK["监控 APP<br/>NotificationListenerService"]
    end
    Buyer["付款用户"]

    SDK -- "RSA 签名下单" --> API
    API --> OrderSvc --> DB
    Buyer -- "打开收银台扫码" --> Cashier
    Buyer -- "扫个人码付款" --> WX
    WX -- "到账通知" --> APK
    APK -- "心跳 / 收款推送" --> MonAPI --> OrderSvc
    OrderSvc -- "支付成功" --> Notifier -- "RSA 签名回调" --> NotifyEP
    Expirer --> DB
```

---

## 3. 核心流程

### 3.1 下单到支付成功

```mermaid
sequenceDiagram
    participant M as 商户服务端
    participant S as mpay
    participant U as 用户
    participant P as 收款手机 APP

    M->>S: POST /api/pay/create (pid,type,out_trade_no,money...,sign)
    S->>S: 验签 + 时间戳校验（±300s）
    S->>S: 分配唯一实付金额并加锁，选择收款码
    S-->>M: {code:0, trade_no, pay_type:"jump", pay_info:收银台URL, sign}
    M-->>U: 跳转收银台
    U->>S: GET /pay/{trade_no}
    S-->>U: 二维码 + 「请务必支付 10.01 元」+ 倒计时
    U->>P: 扫码支付 10.01 元
    P->>S: GET /appPush?type=1&price=10.01&t=..&sign=..
    S->>S: 用 (wxpay, 1001分) 查金额锁 → 订单置为已支付 → 释放锁
    S-->>P: {code:1}
    S->>M: GET notify_url?...&trade_status=TRADE_SUCCESS&sign=..
    M-->>S: success
    U->>S: 收银台轮询 /pay/{trade_no}/status
    S-->>U: 已支付，跳转 return_url（附签名参数）
```

### 3.2 订单状态机

```mermaid
stateDiagram-v2
    [*] --> 待支付: 创建订单（加金额锁）
    待支付 --> 已支付: 监控推送匹配成功
    待支付 --> 已关闭: 超时（释放金额锁）
    已关闭 --> 已支付: 后台人工补单
    已支付 --> [*]
```

异步通知状态单独记录：`待通知 → 通知成功 / 通知失败（重试次数用完）`。

---

## 4. 金额分配算法（核心）

金额统一以 **分（int64）** 存储，不使用浮点数。

1. 先删除已过期的金额锁。
2. 从下单金额开始，按 `amount_offset` 配置每次 +1 分（`up`）或 -1 分（`down`）尝试，最多尝试 `max_offset_steps` 次。
3. 每次尝试执行 `INSERT amount_lock(type, real_money, trade_no, expire_at)`，主键是 `(type, real_money)`，冲突时什么都不做（`ON CONFLICT DO NOTHING`）。插入影响 1 行就表示抢到了这个金额。
4. 全部被占用时返回"该金额待支付订单过多，请稍后再试"。

依靠数据库主键保证唯一，所以多实例部署也不会分配出重复金额。支付成功或订单过期时删除对应的锁。

**收款码选择：** 优先用金额等于实付金额的「固定金额码」（用户扫码后不用手动输入金额）；没有就随机选一个该支付方式的「通用码」（用户手动输入金额）。

| 策略 | 优点 | 缺点 |
|---|---|---|
| up（递增，默认） | 商户实收不少于下单金额 | 用户多付几分钱 |
| down（递减） | 用户体验好 | 商户少收几分钱，且金额不能 ≤ 0 |

---

## 5. 数据模型

```mermaid
erDiagram
    MERCHANT ||--o{ ORDER : has
    QRCODE ||--o{ ORDER : used_by
    ORDER ||--o| AMOUNT_LOCK : holds
    ORDER ||--o{ PAYMENT_LOG : matched_by

    MERCHANT {
        string pid UK
        string name
        text public_key "商户RSA公钥"
        int status
    }
    QRCODE {
        string type "alipay/wxpay"
        int64 amount "分,0=通用码"
        text content "收款码解析出的链接"
        int status
    }
    ORDER {
        string trade_no UK
        string pid "UK(pid,out_trade_no)"
        string out_trade_no
        string type
        int64 money "下单金额(分)"
        int64 real_money "实付金额(分)"
        string notify_url
        string return_url
        int status "0待付 1已付 2关闭"
        int notify_status "0待通知 1成功 2失败"
        int notify_count
        datetime next_notify_at
        datetime expire_at
        datetime paid_at
    }
    AMOUNT_LOCK {
        string type PK
        int64 real_money PK
        string trade_no
        datetime expire_at
    }
    PAYMENT_LOG {
        string type
        int64 money
        string trade_no
        bool matched
        string raw
    }
```

另有 `setting(key, value)` 表，用来保存监控端最后一次心跳的时间等。

---

## 6. 对外协议（兼容易支付 V2 SDK）

### 6.1 签名规则（必须和 `EpayCore.class.php` 完全一致）

1. 取出所有参数，去掉 `sign`、`sign_type` 和空值（`trim` 后为空的参数）。
2. 按 key 的 ASCII 升序排序，拼成 `k1=v1&k2=v2`，值不做 URL 编码。
3. 用 **SHA256WithRSA（PKCS#1 v1.5）** 签名，结果做 Base64 编码。
4. 所有请求和响应都带 `timestamp`（秒），收到后校验与当前时间相差不超过 ±300 秒。

| 方向 | 签名方 | 验签方 |
|---|---|---|
| 商户 → 平台（请求） | 商户私钥（PKCS#8） | 平台用商户公钥 |
| 平台 → 商户（响应 / 通知 / 跳转） | 平台私钥 | 商户用平台公钥（SPKI） |

密钥格式：SDK 配置的是去掉 PEM 首尾标记和换行的 Base64 正文。平台私钥在服务端首次启动时自动生成，保存在 `data/platform_private.pem`。

> [!IMPORTANT]
> JSON 响应会被 SDK 整体验签，包括 `code`、`status` 等数字字段。服务端签名时要按 PHP 的字符串化规则处理（`0` 对应 `"0"`），并且响应中禁止出现浮点数和布尔值，金额一律用字符串返回，例如 `"10.00"`。

### 6.2 接口一览

| SDK 方法 | 路径 | 说明 |
|---|---|---|
| `apiPay()` | `POST /api/pay/create` | 服务端下单，返回收银台地址 |
| `pagePay()` / `getPayLink()` | `GET/POST /api/pay/submit` | 下单后 302 跳转到收银台 |
| `queryOrder()` / `orderStatus()` | `POST /api/pay/query` | 按 `trade_no` 或 `out_trade_no` 查询 |
| `refund()` | `POST /api/pay/refund` | 个人码无法原路退款，固定返回错误，需线下处理 |

**下单参数：** `type`（alipay / wxpay）、`out_trade_no`、`money`（元，最多两位小数）、`name`、`notify_url`、`return_url`、`clientip`、`param`、`method`，以及由 SDK 自动补充的 `pid`、`timestamp`、`sign`、`sign_type`。

**下单响应：**
```json
{"code":0,"trade_no":"20261230134500123456","pay_type":"jump",
 "pay_info":"https://pay.example.com/pay/20261230134500123456",
 "timestamp":"1798608900","sign":"...","sign_type":"RSA"}
```
`pay_type` 固定为 `jump`，原因是个人码必须让用户在收银台看到带尾差的精确金额，不能只给一个二维码。

**查询响应字段：** `code, trade_no, out_trade_no, api_trade_no, type, pid, addtime, endtime, name, money, real_money, refundmoney, status(1=已支付), buyer, clientip, param` 加上签名字段。

**错误响应：** `{"code":-1,"msg":"..."}`，不签名，SDK 会直接抛出异常。

### 6.3 异步通知

- 方式：`GET notify_url?参数`，商户用 `$client->verify($_GET)` 验签。
- 参数：`pid, trade_no, out_trade_no, api_trade_no, type, trade_status=TRADE_SUCCESS, name, money, param, addtime, endtime, buyer, timestamp, sign, sign_type`。
- `money` 返回的是**下单金额**，不是实付金额，这样商户核对金额时不受尾差影响。
- 商户响应正文为 `success`（忽略大小写和首尾空白）即视为成功。
- 重试间隔：15s, 15s, 30s, 3m, 10m, 20m, 30m, 1h, 2h，全部用完仍失败就标记为通知失败，可以在后台手动重发。
- Worker 每 5 秒扫描一次，支付成功时会立即触发一轮；并发上限 10，单次请求超时 10 秒。

### 6.4 同步跳转

收银台轮询到"已支付"后，跳转到 `return_url?参数`，参数与异步通知相同并且带签名。商户只能把它用作页面展示，**不能凭这次跳转判断订单已支付**。

---

## 7. 收款监控端（安卓 APK）

### 7.1 通讯协议（兼容 V免签 / vmqApk，可以直接复用现有开源 APP）

| 接口 | 参数 | 签名 |
|---|---|---|
| 心跳 `GET /appHeart` | `t`（毫秒时间戳） | `md5(t + key)` |
| 推送 `GET /appPush` | `t`, `type`（1=微信 2=支付宝）, `price`（如 `10.01`） | `md5(type + price + t + key)` |

- 响应：成功为 `{"code":1,"msg":"成功","data":null}`，失败时 `code` 为 -1。
- APP 扫码配置的内容为 `域名/通讯密钥`，可从后台 `/admin/api/overview` 获取。
- 服务端校验：
  - `t` 与服务器时间相差不超过 ±300 秒（毫秒和秒都兼容）。
  - 签名用常量时间比较。
  - 同一个 `sign` 10 分钟内只接受一次（防重放）。
  - 匹配不到订单的推送也写入 `payment_log`，方便人工补单。
- 在线判定：超过 `offline_seconds`（默认 180 秒）没有心跳就算离线。可配置为离线时拒绝下单。

### 7.2 自研 APK 设计要点（如果不复用 vmqApk）

```mermaid
flowchart TD
    N["系统通知到达"] --> L["NotificationListenerService.onNotificationPosted"]
    L --> F{"包名过滤"}
    F -- "com.tencent.mm" --> WX["正则解析微信到账"]
    F -- "com.eg.android.AlipayGphone" --> ALI["正则解析支付宝到账"]
    F -- 其它 --> X["忽略"]
    WX --> D["去重 (包名+postTime+金额)"]
    ALI --> D
    D --> Q["写入本地队列 (Room)"]
    Q --> S["上报 /appPush，失败按指数退避重试"]
    H["前台 Service 每 30s"] --> HB["/appHeart"]
```

- **通知解析：**
  - 微信：标题为"微信支付"，正文类似 `微信支付收款10.01元`。
  - 支付宝：正文类似 `你已成功收款10.01元` 或 `xx通过扫码向你付款10.01元`。
  - 统一用正则 `(?:收款|付款)(\d+(?:\.\d{1,2})?)元` 提取金额，同时排除"转账"等干扰文本。正则做成可在线下发的配置，适配不同 APP 版本。
- **保活：**
  - 前台 Service 加常驻通知。
  - 引导用户把 APP 加入电池优化白名单、允许自启动。
  - 定期检测通知监听权限是否被系统回收，被回收时调用 `requestRebind`。
- **可靠性：** 推送先写入本地数据库再上报，网络失败时保留在队列中重试。服务端的防重放机制保证重复上报不会重复入账。
- **手机端前置条件：**
  - 微信打开"收款到账语音提醒"和新消息通知。
  - 支付宝打开收钱码到账通知。
  - 收款手机专机专用，常亮、常联网。
- **推荐方案：** 收款手机用微信/支付宝的**商家收款码（经营码）**，到账通知更稳定，风控也比个人码宽松。

---

## 8. 收银台

- 页面 `/pay/:trade_no`：
  - 显示商品名、支付方式和醒目的**实付金额**；有尾差时提示"请务必支付 10.01 元，否则无法自动到账"。
  - 显示服务端生成的二维码 PNG（`/pay/:trade_no/qrcode.png`，用 go-qrcode 生成）和过期倒计时。
- 支付宝订单在手机端额外提供"打开支付宝"按钮：`alipays://platformapi/startapp?saId=10000007&qrcode=<编码后的收款码链接>`。
- 每 2 秒轮询 `/pay/:trade_no/status`。已支付就跳转 `return_url`；已过期就提示用户重新下单、不要再付款。
- 页面模板用 `embed.FS` 打包进二进制，单文件即可部署。

---

## 9. 管理接口

请求头带 `Authorization: Bearer <admin_token>`，用常量时间比较校验。

| 接口 | 说明 |
|---|---|
| `GET /admin/api/overview` | API 地址、平台公钥、监控在线状态、APP 配置串 |
| `POST /admin/api/merchants` | 创建商户（可自带公钥，也可由平台生成密钥对，私钥只返回一次、平台不保存） |
| `GET /admin/api/merchants` · `PATCH /admin/api/merchants/:pid` | 列表 / 启用、禁用 |
| `POST / GET / DELETE /admin/api/qrcodes` | 收款码管理（content 填收款码图片解析出的链接，如 `wxp://f2f0...`、`https://qr.alipay.com/...`） |
| `GET /admin/api/orders` | 订单分页，支持按 status、pid 筛选 |
| `POST /admin/api/orders/:trade_no/paid` | 人工补单（含已关闭的订单） |
| `POST /admin/api/orders/:trade_no/renotify` | 重发通知 |
| `GET /admin/api/payments?matched=0` | 未匹配的到账记录（付错金额、超时后才付款等情况） |

---

## 10. 配置示例

```yaml
server:
  addr: ":8080"
  base_url: "https://pay.example.com"   # 用于生成收银台地址，必须是外网可访问的地址
database:
  driver: sqlite                        # sqlite | mysql
  dsn: "data/mpay.db"
admin_token: "至少16位随机字符串"
platform_key_file: "data/platform_private.pem"
monitor:
  key: "监控APP通讯密钥"
  offline_seconds: 180
  reject_when_offline: true
order:
  expire_minutes: 5
  amount_offset: up                     # up | down
  max_offset_steps: 50
```

---

## 11. 目录结构

```
mpay/
├── cmd/mpay/main.go            # 入口：加载配置、启动 Gin 与后台 Worker、优雅退出
├── internal/
│   ├── config/                 # YAML 配置与默认值、校验
│   ├── model/                  # GORM 模型
│   ├── store/                  # 数据库连接、AutoMigrate（SQLite 用 glebarez 纯 Go 驱动，无需 CGO）
│   ├── service/
│   │   ├── common.go           # 金额工具、平台密钥、签名、通知参数
│   │   ├── order.go            # 下单、金额分配、匹配、补单、过期回收
│   │   ├── notify.go           # 异步通知 Worker
│   │   └── monitor.go          # 心跳、监控签名、防重放
│   ├── handler/                # api.go / cashier.go / monitor.go / admin.go
│   └── web/templates/          # cashier.html、message.html（embed）
├── pkg/epay/                   # Go 版商户 SDK + 签名工具（与 PHP SDK 签名逐字节一致）
└── config.example.yaml
```

---

## 12. 安全与边界情况

| 场景 | 处理 |
|---|---|
| 伪造下单 / 重放请求 | RSA 验签 + timestamp 只在 ±300 秒内有效 |
| 伪造到账推送 | md5 + 通讯密钥 + 时间窗口 + sign 一次性；必须走 HTTPS，防止密钥被抓包 |
| 同一商户订单号重复提交 | 订单仍有效且金额、支付方式都一致时返回原订单，否则报"订单号已存在" |
| 并发下单分配到同一金额 | 数据库主键保证唯一，SQLite 下单连接串行写入 |
| 用户付错金额 / 超时才付款 | 匹配失败，写入 `payment_log`，后台人工补单 |
| 推送重复到达 | 第一次匹配后金额锁已释放，再到达也不会匹配；同一个 sign 直接忽略 |
| 商户通知接口宕机 | 按退避间隔重试，后台可以手动重发；商户也可以主动调用查询接口 |
| 监控 APP 掉线 | 心跳超时后可以拒绝下单，避免用户付了款却无法自动到账 |
| 退款 | 个人码不支持原路退款，接口返回错误，需要线下处理 |
| 时间敏感 | 服务端和商户服务器都必须开启 NTP 时间同步 |

---

## 13. 部署

1. 执行 `go build -o mpay ./cmd/mpay`，得到单个二进制文件，前面用 Nginx/Caddy 反向代理并配置 HTTPS。
2. 首次启动时自动建表并生成平台密钥。调用 `POST /admin/api/merchants` 拿到 `pid`、商户私钥、平台公钥，填入 SDK 对应的环境变量 `EPAY_URL / EPAY_PID / EPAY_PLATFORM_PUBLIC_KEY / EPAY_MERCHANT_PRIVATE_KEY`。
3. 解析微信、支付宝收款码图片得到链接，通过 `POST /admin/api/qrcodes` 录入。
4. 收款手机安装监控 APP，扫描 `monitor_config` 完成配置，确认后台显示在线。
5. 先用 0.01 元做全链路联调：下单 → 付款 → 回调 → 跳转。

---

## 14. 后续可扩展

- 兼容易支付 V1（MD5，`/submit.php`、`/mapi.php`），接入更多现成的商户插件。
- 支持多台监控设备、每台设备独立密钥，收款码按设备分组，可以做负载均衡和风控限额（单码日收款上限）。
- 增加 Web 管理后台页面、到账/掉线告警（Server 酱、Telegram、企业微信机器人）。
- 后台上传收款码图片，服务端自动解析二维码内容（gozxing）。
