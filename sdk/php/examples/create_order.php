<?php
declare(strict_types=1);

/**
 * 商户下单接入示例：支持服务端 API 下单（apiPay）与页面跳转下单（pagePay / getPayLink）
 *
 * 使用方式：
 * - ?mode=api  （默认）调用服务端接口创建订单，拿到收银台地址 pay_info 后跳转
 * - ?mode=page 生成自动提交的 POST 表单 HTML 并跳转收银台
 * - ?mode=link 生成带签名的 GET 跳转 URL 并 302 重定向至收银台
 */

require_once dirname(__DIR__) . '/EpayCore.class.php';
$config = require dirname(__DIR__) . '/config.example.php';

$client = new EpayCore($config);

// 构造商户侧唯一订单号，金额单位为「元」（最多两位小数）
$outTradeNo = 'M' . date('YmdHis') . random_int(1000, 9999);
$params = [
    'type' => $_GET['type'] ?? 'wxpay',                   // 支付方式：wxpay（微信）或 alipay（支付宝）
    'out_trade_no' => $outTradeNo,                        // 商户唯一订单号
    'money' => '10.00',                                   // 下单金额（元）
    'name' => 'VIP会员月卡',                               // 商品名称
    'notify_url' => 'https://merchant.example.com/notify.php', // 异步回调地址（外网可访问）
    'return_url' => 'https://merchant.example.com/return.php', // 支付后同步跳转地址
    'clientip' => $_SERVER['REMOTE_ADDR'] ?? '127.0.0.1', // 付款用户 IP
    'param' => 'uid=1001',                                // 业务扩展参数（回调时原样返回）
];

$mode = $_GET['mode'] ?? 'api';

try {
    if ($mode === 'page') {
        // 方式一：输出自动提交 HTML 表单，浏览器自动 POST 到 /api/pay/submit 并 302 进收银台
        header('Content-Type: text/html; charset=UTF-8');
        echo $client->pagePay($params, '正在前往收银台...');
        exit;
    }

    if ($mode === 'link') {
        // 方式二：生成带签名的跳转链接并直接 302 重定向
        $payLink = $client->getPayLink($params);
        header('Location: ' . $payLink);
        exit;
    }

    // 方式三（推荐）：服务端 API 下单（POST /api/pay/create）
    // mpay 为个人码模式，pay_type 固定返回 "jump"，必须引导用户跳转至 pay_info 收银台查看带尾差的精确实付金额
    $result = $client->apiPay($params);

    if (($result['pay_type'] ?? '') === 'jump' && !empty($result['pay_info'])) {
        // 可直接 302 跳转，或在 AJAX 场景下把 $result['pay_info'] 返回给前端跳转
        header('Content-Type: application/json; charset=UTF-8');
        echo json_encode([
            'code' => 0,
            'out_trade_no' => $outTradeNo,
            'trade_no' => $result['trade_no'] ?? '',
            'cashier_url' => $result['pay_info'],
        ], JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES);
        exit;
    }

    throw new \RuntimeException('未预期的支付响应类型: ' . ($result['pay_type'] ?? 'unknown'));
} catch (\Throwable $e) {
    http_response_code(500);
    header('Content-Type: application/json; charset=UTF-8');
    echo json_encode([
        'code' => -1,
        'msg' => $e->getMessage(),
    ], JSON_UNESCAPED_UNICODE);
}
