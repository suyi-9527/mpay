<?php
declare(strict_types=1);

/* *
 * 彩虹易支付 V2 (RSA) SDK 服务类（PHP 8+ 加固版）
 * 说明：
 * 包含发起支付、查询订单、订单退款、回调验签等功能，与 mpay 服务端 RSA-SHA256 签名逐字节兼容。
 */

class EpayCore
{
    private string $apiurl;
    private string $pid;
    private string $platform_public_key;
    private string $merchant_private_key;

    private string $sign_type = 'RSA';

    public function __construct($config)
    {
        $config = is_array($config) ? $config : [];
        $this->apiurl = rtrim((string)($config['apiurl'] ?? ''), '/') . '/';
        $this->pid = (string)($config['pid'] ?? '');
        $this->platform_public_key = trim((string)($config['platform_public_key'] ?? ''));
        $this->merchant_private_key = trim((string)($config['merchant_private_key'] ?? ''));
    }

    // 发起支付（页面跳转自动提交表单）
    public function pagePay($param_tmp, $button = '正在跳转'): string
    {
        $requrl = $this->apiurl . 'api/pay/submit';
        $param = $this->buildRequestParam(is_array($param_tmp) ? $param_tmp : []);

        $escape = static function ($value): string {
            return htmlspecialchars((string)$value, ENT_QUOTES | ENT_SUBSTITUTE, 'UTF-8');
        };
        $html = '<form id="dopay" action="' . $escape($requrl) . '" method="post">';
        foreach ($param as $k => $v) {
            $html .= '<input type="hidden" name="' . $escape($k) . '" value="' . $escape($v) . '"/>';
        }
        $html .= '<input type="submit" value="' . $escape($button) . '"></form><script>document.getElementById("dopay").submit();</script>';

        return $html;
    }

    // 发起支付（获取跳转链接）
    public function getPayLink($param_tmp): string
    {
        $requrl = $this->apiurl . 'api/pay/submit';
        $param = $this->buildRequestParam(is_array($param_tmp) ? $param_tmp : []);
        return $requrl . '?' . http_build_query($param);
    }

    // 发起支付（服务端 API 接口）
    public function apiPay($params): array
    {
        return $this->execute('api/pay/create', is_array($params) ? $params : []);
    }

    // 发起 API 请求并校验响应签名
    public function execute($path, $params): array
    {
        $path = ltrim((string)$path, '/');
        $requrl = $this->apiurl . $path;
        $param = $this->buildRequestParam(is_array($params) ? $params : []);
        $response = $this->getHttpResponse($requrl, http_build_query($param));
        $arr = json_decode($response, true);
        if (is_array($arr) && isset($arr['code']) && (string)$arr['code'] === '0') {
            if (!$this->verify($arr)) {
                throw new \Exception('返回数据验签失败');
            }
            return $arr;
        }
        $msg = is_array($arr) && isset($arr['msg']) && trim((string)$arr['msg']) !== ''
            ? (string)($arr['msg'] ?? '请求失败')
            : '请求失败';
        throw new \Exception($msg);
    }

    // 异步通知 / 同步跳转 / 响应数据验签
    public function verify($arr): bool
    {
        if (!is_array($arr) || empty($arr['sign']) || !is_string($arr['sign']) || ($arr['sign_type'] ?? '') !== 'RSA') {
            return false;
        }

        if (empty($arr['timestamp']) || !is_numeric($arr['timestamp']) || abs(time() - (int)$arr['timestamp']) > 300) {
            return false;
        }

        return $this->rsaPublicVerify($this->getSignContent($arr), $arr['sign']);
    }

    // 查询订单是否已支付
    public function orderStatus($trade_no): bool
    {
        $result = $this->queryOrder($trade_no);
        return isset($result['status']) && (string)$result['status'] === '1';
    }

    // 查询订单详情
    public function queryOrder($trade_no): array
    {
        $params = [
            'trade_no' => (string)$trade_no,
        ];
        return $this->execute('api/pay/query', $params);
    }

    // 订单退款
    public function refund($out_refund_no, $trade_no, $money): array
    {
        $params = [
            'trade_no' => (string)$trade_no,
            'money' => (string)$money,
            'out_refund_no' => (string)$out_refund_no,
        ];
        return $this->execute('api/pay/refund', $params);
    }

    private function buildRequestParam(array $params): array
    {
        $params['pid'] = $this->pid;
        $params['timestamp'] = (string)time();
        $mysign = $this->getSign($params);
        $params['sign'] = $mysign;
        $params['sign_type'] = $this->sign_type;
        return $params;
    }

    // 生成签名
    private function getSign(array $params): string
    {
        return $this->rsaPrivateSign($this->getSignContent($params));
    }

    // 获取待签名字符串
    private function getSignContent(array $params): string
    {
        ksort($params);
        $signstr = '';
        foreach ($params as $k => $v) {
            if (is_array($v) || is_object($v) || $this->isEmpty($v) || $k === 'sign' || $k === 'sign_type') {
                continue;
            }
            $signstr .= '&' . $k . '=' . $v;
        }
        return $signstr === '' ? '' : substr($signstr, 1);
    }

    private function isEmpty($value): bool
    {
        return $value === null || $value === false || trim((string)$value) === '';
    }

    // 商户私钥签名（SHA256WithRSA）
    private function rsaPrivateSign(string $data): string
    {
        if ($this->merchant_private_key === '') {
            throw new \Exception('签名失败，商户私钥错误');
        }
        if (str_contains($this->merchant_private_key, '-----BEGIN')) {
            $key = $this->merchant_private_key;
        } else {
            $clean = preg_replace('/\s+/', '', $this->merchant_private_key) ?? '';
            $key = "-----BEGIN PRIVATE KEY-----\n" .
                wordwrap($clean, 64, "\n", true) .
                "\n-----END PRIVATE KEY-----";
        }
        $privatekey = openssl_get_privatekey($key);
        if (!$privatekey) {
            throw new \Exception('签名失败，商户私钥错误');
        }
        if (!openssl_sign($data, $sign, $privatekey, OPENSSL_ALGO_SHA256)) {
            throw new \Exception('签名失败，openssl_sign 执行错误');
        }
        return base64_encode($sign);
    }

    // 平台公钥验签（SHA256WithRSA）
    private function rsaPublicVerify(string $data, string $sign): bool
    {
        if ($this->platform_public_key === '') {
            throw new \Exception('验签失败，平台公钥错误');
        }
        if (str_contains($this->platform_public_key, '-----BEGIN')) {
            $key = $this->platform_public_key;
        } else {
            $clean = preg_replace('/\s+/', '', $this->platform_public_key) ?? '';
            $key = "-----BEGIN PUBLIC KEY-----\n" .
                wordwrap($clean, 64, "\n", true) .
                "\n-----END PUBLIC KEY-----";
        }
        $publickey = openssl_get_publickey($key);
        if (!$publickey) {
            throw new \Exception('验签失败，平台公钥错误');
        }
        $decoded = base64_decode($sign);
        $result = openssl_verify($data, $decoded, $publickey, OPENSSL_ALGO_SHA256);
        return $result === 1;
    }

    // 请求外部 HTTP 资源
    private function getHttpResponse(string $url, $post = false, int $timeout = 10): string
    {
        $ch = curl_init($url);
        if ($ch === false) {
            throw new \Exception('cURL 初始化失败');
        }
        curl_setopt($ch, CURLOPT_TIMEOUT, $timeout);
        curl_setopt($ch, CURLOPT_SSL_VERIFYPEER, true);
        curl_setopt($ch, CURLOPT_SSL_VERIFYHOST, 2);
        $httpheader = [
            'Accept: */*',
            'Accept-Language: zh-CN,zh;q=0.8',
            'Connection: close',
        ];
        curl_setopt($ch, CURLOPT_HTTPHEADER, $httpheader);
        curl_setopt($ch, CURLOPT_HEADER, false);
        curl_setopt($ch, CURLOPT_RETURNTRANSFER, true);
        if ($post !== false && $post !== null && $post !== '') {
            curl_setopt($ch, CURLOPT_POST, true);
            curl_setopt($ch, CURLOPT_POSTFIELDS, $post);
        }
        $response = curl_exec($ch);
        if ($response === false || curl_errno($ch) !== 0) {
            $errno = curl_errno($ch);
            $error = curl_error($ch);
            curl_close($ch);
            throw new \Exception('网络请求失败(' . $errno . '): ' . $error);
        }
        curl_close($ch);
        return (string)$response;
    }
}
