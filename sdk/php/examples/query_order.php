<?php
declare(strict_types=1);

/**
 * 订单查询示例：演示 queryOrder / orderStatus 以及按商户单号 out_trade_no 查询
 *
 * 使用方式：
 * - ?trade_no=20261230134500123456      按平台订单号查询
 * - ?out_trade_no=M202612301345001234   按商户订单号查询
 */

require_once dirname(__DIR__) . '/EpayCore.class.php';
$config = require dirname(__DIR__) . '/config.example.php';

$client = new EpayCore($config);

$tradeNo = trim((string)($_GET['trade_no'] ?? ''));
$outTradeNo = trim((string)($_GET['out_trade_no'] ?? ''));

header('Content-Type: application/json; charset=UTF-8');

try {
    if ($tradeNo !== '') {
        // 1. 按平台订单号查询详情，以及使用 orderStatus 快速判断布尔支付状态
        $order = $client->queryOrder($tradeNo);
        $isPaid = $client->orderStatus($tradeNo);
    } elseif ($outTradeNo !== '') {
        // 2. 按商户订单号查询（调用 /api/pay/query）
        $order = $client->execute('api/pay/query', [
            'out_trade_no' => $outTradeNo,
        ]);
        $isPaid = isset($order['status']) && (string)$order['status'] === '1';
    } else {
        http_response_code(400);
        echo json_encode([
            'code' => -1,
            'msg' => '请提供 trade_no 或 out_trade_no 参数',
        ], JSON_UNESCAPED_UNICODE);
        exit;
    }

    // 注意：money 为商户下单金额，real_money 为分配尾差后的用户实际应付金额
    echo json_encode([
        'code' => 0,
        'paid' => $isPaid,
        'order' => $order,
    ], JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES);
} catch (\Throwable $e) {
    http_response_code(500);
    echo json_encode([
        'code' => -1,
        'msg' => $e->getMessage(),
    ], JSON_UNESCAPED_UNICODE);
}
