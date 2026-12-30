<?php
declare(strict_types=1);

/**
 * 易支付 V2 (RSA) 商户配置示例
 *
 * 安全建议：
 * 1. 请将本配置文件与 EpayCore.class.php 放置在 Web 公开目录（public / wwwroot）之外。
 * 2. 推荐通过服务端环境变量注入密钥，切勿将真实私钥提交至代码仓库或发送到前端浏览器。
 * 3. 密钥格式均为去掉 PEM 首尾标记（-----BEGIN ...-----）与换行符后的 Base64 正文字符串。
 */
return [
    // mpay 网关根地址（需使用 HTTPS，例如 https://pay.example.com/）
    'apiurl' => rtrim((string)(getenv('EPAY_URL') ?: ''), '/') . '/',

    // 商户 ID（由 mpay 管理接口 POST /admin/api/merchants 创建获得）
    'pid' => (string)(getenv('EPAY_PID') ?: ''),

    // mpay 平台 RSA 公钥（SPKI Base64 正文，用于验证平台响应与异步通知签名）
    'platform_public_key' => (string)(getenv('EPAY_PLATFORM_PUBLIC_KEY') ?: ''),

    // 商户 RSA 私钥（PKCS#8 Base64 正文，用于对商户发起的 API 请求签名）
    'merchant_private_key' => (string)(getenv('EPAY_MERCHANT_PRIVATE_KEY') ?: ''),
];
