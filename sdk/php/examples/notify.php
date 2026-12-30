<?php
declare(strict_types=1);

/**
 * 异步通知回调处理标准模板（notify_url）
 *
 * mpay 服务端在监控到收款成功后，会以 GET 方式携带 RSA 签名参数请求本接口。
 * 商户必须在验签并完成幂等入账后，输出纯文本 "success"（不含多余 HTML）。
 */

require_once dirname(__DIR__) . '/EpayCore.class.php';
$config = require dirname(__DIR__) . '/config.example.php';

$client = new EpayCore($config);
$params = $_GET;

header('Content-Type: text/plain; charset=UTF-8');

try {
    // 1. RSA-SHA256 平台公钥验签（内部已包含 timestamp ±300 秒防重放校验）
    if (!$client->verify($params)) {
        http_response_code(400);
        echo 'fail: signature verification failed';
        exit;
    }

    // 2. 核对商户号 pid 与交易状态 trade_status
    if ((string)($params['pid'] ?? '') !== (string)$config['pid']) {
        http_response_code(400);
        echo 'fail: pid mismatch';
        exit;
    }

    if (($params['trade_status'] ?? '') !== 'TRADE_SUCCESS') {
        // 非支付成功状态不入账，直接返回 fail 或按业务忽略
        http_response_code(400);
        echo 'fail: unexpected trade_status';
        exit;
    }

    $outTradeNo = trim((string)($params['out_trade_no'] ?? ''));
    $tradeNo = trim((string)($params['trade_no'] ?? ''));
    $moneyStr = trim((string)($params['money'] ?? ''));

    if ($outTradeNo === '' || $tradeNo === '' || !preg_match('/^\d+(?:\.\d{1,2})?$/', $moneyStr)) {
        http_response_code(400);
        echo 'fail: invalid order parameters';
        exit;
    }

    // 将回调金额转为「分」（整数）再与本地订单比对，避免浮点数精度问题。
    // 注意：mpay 回调中的 money 字段固定为【商户原始下单金额】（非带尾差的实付金额），可直接精确比对！
    $notifyMoneyCents = (int)round((float)$moneyStr * 100);

    /*
     * 3. 查询本地订单并核对金额 + 执行幂等更新（以下为数据库伪代码参考）：
     *
     * $pdo->beginTransaction();
     * $stmt = $pdo->prepare('SELECT id, amount_cents, status FROM merchant_orders WHERE out_trade_no = ? FOR UPDATE');
     * $stmt->execute([$outTradeNo]);
     * $localOrder = $stmt->fetch(PDO::FETCH_ASSOC);
     *
     * if (!$localOrder) {
     *     $pdo->rollBack();
     *     http_response_code(404);
     *     echo 'fail: order not found';
     *     exit;
     * }
     *
     * // 核对下单金额（分）是否完全一致
     * if ((int)$localOrder['amount_cents'] !== $notifyMoneyCents) {
     *     $pdo->rollBack();
     *     http_response_code(400);
     *     echo 'fail: amount mismatch';
     *     exit;
     * }
     *
     * // 幂等判断：如果订单已经是已支付状态，直接提交事务并返回 success，避免重复发货
     * if ($localOrder['status'] !== 'paid') {
     *     $upd = $pdo->prepare('UPDATE merchant_orders SET status = ?, platform_trade_no = ?, paid_at = NOW() WHERE id = ? AND status = ?');
     *     $upd->execute(['paid', $tradeNo, $localOrder['id'], 'pending']);
     *     // TODO: 在同一事务或可靠消息队列中触发发货 / 开通会员权益
     * }
     * $pdo->commit();
     */

    // 示例：假设本地订单核对通过（接入时请替换为上方真实数据库查询与幂等更新逻辑）
    if ($notifyMoneyCents <= 0) {
        http_response_code(400);
        echo 'fail: invalid amount';
        exit;
    }

    // 4. 处理成功，必须返回纯文本 success，mpay 收到后停止重试
    echo 'success';
} catch (\Throwable $e) {
    // 返回非 success 状态，mpay 异步通知 Worker 将按退避策略自动重试
    http_response_code(500);
    echo 'fail';
}
