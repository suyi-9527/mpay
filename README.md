# mpay 个人码支付系统

> 技术栈：**Go + Gin + GORM（SQLite / MySQL）** · 对外协议：**100% 兼容彩虹易支付 V2（RSA）** · 监控协议：**兼容开源 V免签（vmqApk）** · **零外部依赖单二进制部署**

> [!WARNING]
> 个人收款码用于经营性收款，可能违反《中国人民银行关于进一步加强支付结算管理防范电信网络新型违法犯罪有关事项的通知》等规定，存在被风控、冻结收款码的风险。本项目仅适合个人或小规模自用（例如个人博客打赏、自有小工具收费），严禁用于"跑分"、代收或给第三方提供收款。

---

## 核心特性

- **唯一实付金额并发锁**：以「分（`int64`）」为单位分配唯一实付金额（支持 `up` 递增 / `down` 递减），依靠数据库联合主键 `(type, real_money)` 保证高并发绝不撞单。
- **易支付 V2（RSA）逐字节兼容**：支持 `POST /api/pay/create`、`GET/POST /api/pay/submit`、`GET/POST /api/pay/query`、`POST /api/pay/refund`，现有商户直接使用 `EpayCore.class.php` 或 Go SDK 即可接入。
- **开箱即用收银台与可视化后台**：
  - `/pay/:trade_no`：自适应微信绿 / 支付宝蓝收银台，醒目提示尾差实付金额、实时倒计时、过期遮罩、一键复制金额、支付宝手机端拉起（`alipays://`）、每 2 秒状态轮询自动跳回商户。
  - `/admin`：内置无外部 CDN 的单页管理控制台（Bearer Token 鉴权），支持监控扫码配置二维码、商户管理（自动生成 RSA 密钥对）、收款码管理、订单中心（人工补单 / 重发通知）、未匹配收款流水排查。
- **兼容开源 V免签监控 APP**：直接兼容 `vmqApk`（`/appHeart`、`/appPush`），MD5 签名 + ±300s 时间窗口 + 10 分钟防重放，支持监控掉线自动拦截下单。
- **单二进制部署**：前端模板通过 `embed.FS` 编译进程序，SQLite 采用纯 Go 驱动（无需 CGO）。

---

## 快速上手

### 1. 编译与配置

```bash
go build -o mpay ./cmd/mpay
cp config.example.yaml config.yaml
```

编辑 `config.yaml`，务必修改以下字段：
- `server.base_url`：外网可访问的 HTTPS 地址（如 `https://pay.example.com`），用于生成收银台与回调配置。
- `admin_token`：至少 16 位随机字符串，用于登录 `/admin`。
- `monitor.key`：至少 8 位随机字符串，用于 V免签监控 APP 通讯签名。

### 2. 启动服务

```bash
./mpay -config config.yaml
```

首次启动会自动建表并生成平台 RSA-2048 私钥（默认位于 `data/platform_private.pem`）。建议生产环境前置 Nginx / Caddy 配置 HTTPS 反向代理。

### 3. 初始化配置（在 `/admin` 完成）

1. 访问 `https://你的域名/admin`，输入 `config.yaml` 中的 `admin_token` 登录。
2. 在 **系统概览** 用收款手机上的 V免签监控 APP（`vmqApk`）扫描配置二维码，确认状态变为「在线」。
3. 在 **收款码管理** 录入微信/支付宝收款码解析出的链接（如 `wxp://f2f0...`、`https://qr.alipay.com/...`；金额留空或 `0` 表示通用码，也可录固定金额码）。
4. 在 **商户管理** 新建商户（留空公钥即可自动生成 RSA 密钥对），保存只显示一次的 `merchant_private_key` 与平台公钥。

---

## 商户接入指南

### PHP 8+ 接入（`sdk/php/`）

已对 `EpayCore.class.php` 进行 PHP 8+ 严格类型与异常处理加固，完整示例见 [`sdk/php/examples/`](sdk/php/examples)：

```php
require __DIR__ . '/sdk/php/EpayCore.class.php';
$client = new EpayCore(require __DIR__ . '/sdk/php/config.example.php');

// 服务端下单，返回 pay_type=jump 与收银台 URL
$res = $client->apiPay([
    'type'         => 'wxpay',
    'out_trade_no' => 'ORD_' . time(),
    'money'        => '10.00',
    'name'         => '测试商品',
    'notify_url'   => 'https://merchant.example.com/notify.php',
    'return_url'   => 'https://merchant.example.com/return.php',
]);
```

### Go SDK 接入（`pkg/epay/`）

```go
cli, err := epay.NewClient("https://pay.example.com/", pid, platformPubKey, merchantPrivKey)
res, err := cli.APIPay(map[string]string{
    "type":         "alipay",
    "out_trade_no": "ORD_1001",
    "money":        "10.00",
    "name":         "测试商品",
    "notify_url":   "https://merchant.example.com/notify",
    "return_url":   "https://merchant.example.com/return",
})
```

### 接入注意事项

1. **`notify_url` 建议不要携带额外查询参数**：服务端对标准通知字段签名，若 `notify_url` 带有框架路由参数（如 `?s=/pay/notify`）且直接把整个 `$_GET` 传给 `verify($_GET)`，额外参数会破坏签名校验（请使用纯路径或在验签前剔除自有路由参数）。
2. **异步通知核对原价 `money`**：异步通知与同步跳转中的 `money` 字段返回**商户下单金额**（而非带尾差的实付金额），确保商户核对订单金额不受尾差影响；收到通知核对 `pid`、`trade_status === 'TRADE_SUCCESS'` 与订单金额后幂等更新并回复 `success`。
3. **同步跳转仅作展示**：切勿仅凭 `return_url` 跳转确认收款，务必以异步通知或 `queryOrder` 结果为准。
4. **NTP 时间同步**：RSA 与监控协议均校验 ±300 秒时间窗口，请确保服务端与商户服务器时间准确。

---

## 接口一览

| 模块 | 方法与路径 | 说明 |
|---|---|---|
| 健康检查 | `GET /healthz` | 服务存活检查 |
| 易支付 V2 | `POST /api/pay/create` | 服务端下单（返回收银台跳转地址） |
| 易支付 V2 | `GET/POST /api/pay/submit` | 跳转下单（302 重定向到收银台） |
| 易支付 V2 | `GET/POST /api/pay/query` | 查询订单状态与实付金额 |
| 易支付 V2 | `POST /api/pay/refund` | 个人码不支持原路退款，返回提示错误 |
| 收银台 | `GET /pay/:trade_no` | 收银台页面（`/qrcode.png`、`/status`） |
| 监控端 | `GET/POST /appHeart`、`GET/POST /appPush` | 兼容 V免签心跳与收款通知推送 |
| 管理后台 | `GET /admin` | 可视化管理控制台 |
| 管理 API | `/admin/api/*` | 概览、配置二维码、商户、收款码、订单、流水 |

---

## 目录结构

```text
mpay/
├── cmd/mpay/main.go            # 入口：配置加载、后台 Worker、优雅退出
├── internal/
│   ├── config/                 # YAML 配置解析、默认值与校验
│   ├── model/                  # GORM 数据模型
│   ├── store/                  # SQLite (纯 Go) / MySQL 连接与迁移
│   ├── service/                # 订单与金额锁、异步通知、监控端服务
│   ├── handler/                # API / 收银台 / 监控 / 管理后台处理器
│   ├── router/                 # Gin 路由注册
│   └── web/                    # embed.FS 与 cashier/message/admin 模板
├── pkg/epay/                   # Go 版易支付 V2 SDK 与 RSA 签名工具
├── sdk/php/                    # PHP 8+ 加固版 EpayCore SDK 与接入示例
├── e2e_test.go                 # 全链路 E2E 与 Go × PHP 8 跨语言联调测试
├── config.example.yaml         # 配置文件模板
└── DESIGN.md                   # 系统设计文档
```

---

## 运行测试

```bash
go vet ./...
go test -count=1 -v ./...
```
