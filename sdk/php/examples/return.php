<?php
declare(strict_types=1);

/**
 * 同步跳转页面展示模板（return_url）
 *
 * 【重要安全说明】
 * 收银台轮询到支付成功后会引导用户浏览器跳转至本页面并附带签名参数。
 * 本页面验签结果【仅用于前端展示支付结果提示】，绝不可作为订单入账或发货依据！
 * 真实入账状态必须以服务端异步通知（notify.php）或主动调用 queryOrder 查单结果为准。
 */

require_once dirname(__DIR__) . '/EpayCore.class.php';
$config = require dirname(__DIR__) . '/config.example.php';

$client = new EpayCore($config);
$params = $_GET;

$escape = static function ($value): string {
    return htmlspecialchars((string)$value, ENT_QUOTES | ENT_SUBSTITUTE, 'UTF-8');
};

$verified = false;
$errorMsg = '';

try {
    if ($client->verify($params)
        && (string)($params['pid'] ?? '') === (string)$config['pid']
        && ($params['trade_status'] ?? '') === 'TRADE_SUCCESS'
    ) {
        $verified = true;
    } else {
        $errorMsg = '签名校验未通过或链接已过期，请返回商户订单中心查看最新支付状态。';
    }
} catch (\Throwable $e) {
    $errorMsg = '支付结果校验异常，请以订单中心实际状态为准。';
}

header('Content-Type: text/html; charset=UTF-8');
?>
<!DOCTYPE html>
<html lang="zh-CN">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>支付结果提示</title>
    <style>
        body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background: #f5f7fa; margin: 0; padding: 40px 16px; color: #1f2937; }
        .card { max-width: 480px; margin: 0 auto; background: #ffffff; border-radius: 12px; padding: 28px 24px; box-shadow: 0 4px 16px rgba(0, 0, 0, 0.06); }
        h1 { font-size: 20px; margin: 0 0 16px; }
        .ok { color: #059669; }
        .warn { color: #d97706; }
        .meta { font-size: 14px; line-height: 1.8; background: #f9fafb; padding: 12px 16px; border-radius: 8px; margin: 16px 0; }
        .tip { font-size: 12px; color: #6b7280; margin-top: 16px; }
    </style>
</head>
<body>
<div class="card">
    <?php if ($verified): ?>
        <h1 class="ok">支付已完成，正在为您处理订单</h1>
        <div class="meta">
            <div>商户订单号：<?= $escape($params['out_trade_no'] ?? '') ?></div>
            <div>平台流水号：<?= $escape($params['trade_no'] ?? '') ?></div>
            <div>订单金额：¥<?= $escape($params['money'] ?? '') ?></div>
            <div>商品名称：<?= $escape($params['name'] ?? '') ?></div>
        </div>
        <p class="tip">注：本页面仅作付款结果展示，最终发货与到账状态以系统异步通知确认结果为准。</p>
    <?php else: ?>
        <h1 class="warn">暂无法确认跳转凭证</h1>
        <p><?= $escape($errorMsg) ?></p>
    <?php endif; ?>
</div>
</body>
</html>
