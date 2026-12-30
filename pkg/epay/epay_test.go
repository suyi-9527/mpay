package epay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// pipeListener provides an in-memory net.Conn fallback when running inside a Windows
// sandbox that blocks loopback TCP connectex, while using real TCP outside the sandbox.
type pipeListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

func (l *pipeListener) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if c, err := (&net.Dialer{}).DialContext(ctx, network, addr); err == nil {
		return c, nil
	}
	c1, c2 := net.Pipe()
	select {
	case l.ch <- c2:
		return c1, nil
	case <-l.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

func attachTestServer(t *testing.T, srv *httptest.Server, cli *http.Client) {
	t.Helper()
	pl := newPipeListener()
	go func() { _ = srv.Config.Serve(pl) }()
	t.Cleanup(func() { _ = pl.Close() })
	cli.Transport = &http.Transport{DialContext: pl.DialContext}
}

func TestKeyPairAndDualFormatParsing(t *testing.T) {
	privB64, pubB64, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair failed: %v", err)
	}
	if strings.Contains(privB64, "-----") || strings.Contains(pubB64, "-----") {
		t.Fatalf("expected raw base64 without PEM headers")
	}

	// 1. Parse raw Base64 (PKCS#8 private & SPKI public), including embedded whitespace/newlines.
	privFromB64, err := ParsePrivateKey("  " + privB64[:64] + "\r\n" + privB64[64:] + "\t ")
	if err != nil {
		t.Fatalf("ParsePrivateKey(PKCS#8 base64) failed: %v", err)
	}
	if privFromB64.N.BitLen() != 2048 {
		t.Fatalf("expected 2048-bit key, got %d", privFromB64.N.BitLen())
	}

	pubFromB64, err := ParsePublicKey("\n" + pubB64[:64] + " \n " + pubB64[64:])
	if err != nil {
		t.Fatalf("ParsePublicKey(SPKI base64) failed: %v", err)
	}
	if pubFromB64.N.Cmp(privFromB64.N) != 0 || pubFromB64.E != privFromB64.E {
		t.Fatalf("parsed public key does not match private key")
	}

	// 2. Parse PEM format (PKCS#8 PRIVATE KEY & SPKI PUBLIC KEY).
	pkcs8DER, err := x509.MarshalPKCS8PrivateKey(privFromB64)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey failed: %v", err)
	}
	pkcs8PEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8DER}))
	privFromPKCS8PEM, err := ParsePrivateKey(pkcs8PEM)
	if err != nil {
		t.Fatalf("ParsePrivateKey(PKCS#8 PEM) failed: %v", err)
	}
	if privFromPKCS8PEM.D.Cmp(privFromB64.D) != 0 {
		t.Fatalf("PKCS#8 PEM private key mismatch")
	}

	spkiDER, err := x509.MarshalPKIXPublicKey(pubFromB64)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey failed: %v", err)
	}
	spkiPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: spkiDER}))
	pubFromSPKIPEM, err := ParsePublicKey(spkiPEM)
	if err != nil {
		t.Fatalf("ParsePublicKey(SPKI PEM) failed: %v", err)
	}
	if pubFromSPKIPEM.N.Cmp(pubFromB64.N) != 0 {
		t.Fatalf("SPKI PEM public key mismatch")
	}

	// 3. Parse PKCS#1 format (both PEM and headerless Base64).
	pkcs1PrivDER := x509.MarshalPKCS1PrivateKey(privFromB64)
	pkcs1PrivPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: pkcs1PrivDER}))
	if _, err := ParsePrivateKey(pkcs1PrivPEM); err != nil {
		t.Fatalf("ParsePrivateKey(PKCS#1 PEM) failed: %v", err)
	}
	if _, err := ParsePrivateKey(base64.StdEncoding.EncodeToString(pkcs1PrivDER)); err != nil {
		t.Fatalf("ParsePrivateKey(PKCS#1 base64) failed: %v", err)
	}

	pkcs1PubDER := x509.MarshalPKCS1PublicKey(pubFromB64)
	pkcs1PubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: pkcs1PubDER}))
	if _, err := ParsePublicKey(pkcs1PubPEM); err != nil {
		t.Fatalf("ParsePublicKey(PKCS#1 PEM) failed: %v", err)
	}
	if _, err := ParsePublicKey(base64.StdEncoding.EncodeToString(pkcs1PubDER)); err != nil {
		t.Fatalf("ParsePublicKey(PKCS#1 base64) failed: %v", err)
	}

	// 4. Error cases: invalid PEM, invalid base64, non-RSA ECDSA keys.
	if _, err := ParsePrivateKey("-----BEGIN PRIVATE KEY-----\nnot-valid-pem"); err == nil {
		t.Fatalf("expected error on malformed PEM private key")
	}
	if _, err := ParsePublicKey("@@@invalid_base64@@@"); err == nil {
		t.Fatalf("expected error on malformed base64 public key")
	}
	if _, err := ParsePrivateKey(base64.StdEncoding.EncodeToString([]byte("corrupted-der"))); err == nil {
		t.Fatalf("expected error on corrupted DER private key")
	}
	if _, err := ParsePublicKey(base64.StdEncoding.EncodeToString([]byte("corrupted-der"))); err == nil {
		t.Fatalf("expected error on corrupted DER public key")
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey failed: %v", err)
	}
	ecPrivDER, _ := x509.MarshalPKCS8PrivateKey(ecKey)
	if _, err := ParsePrivateKey(base64.StdEncoding.EncodeToString(ecPrivDER)); err == nil {
		t.Fatalf("expected error when parsing ECDSA private key as RSA")
	}
	ecPubDER, _ := x509.MarshalPKIXPublicKey(&ecKey.PublicKey)
	if _, err := ParsePublicKey(base64.StdEncoding.EncodeToString(ecPubDER)); err == nil {
		t.Fatalf("expected error when parsing ECDSA public key as RSA")
	}
}

func TestSignContent(t *testing.T) {
	params := map[string]string{
		"sign":         "should_be_skipped",
		"sign_type":    "RSA",
		"empty":        "",
		"spaces":       "   ",
		"php_ws":       " \t\n\r\x00\x0B ",
		"notify_url":   "https://pay.example.com/notify?foo=1&bar=2",
		"name":         "VIP会员+月卡/测试",
		"money":        "10.00",
		"B_upper":      "upper_before_lower",
		"_underscore":  "after_upper_before_lower",
		"a":            "1",
		"aa":           "2",
		"padded_value": " keep spaces ",
	}

	got := SignContent(params)
	// ASCII order: 'B'(66) < '_'(95) < 'a'(97) < "aa" < "money" < "name" < "notify_url" < "padded_value"
	want := "B_upper=upper_before_lower" +
		"&_underscore=after_upper_before_lower" +
		"&a=1" +
		"&aa=2" +
		"&money=10.00" +
		"&name=VIP会员+月卡/测试" +
		"&notify_url=https://pay.example.com/notify?foo=1&bar=2" +
		"&padded_value= keep spaces "

	if got != want {
		t.Fatalf("SignContent mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestRSASignAndVerify(t *testing.T) {
	privB64, pubB64, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair failed: %v", err)
	}
	priv, _ := ParsePrivateKey(privB64)
	pub, _ := ParsePublicKey(pubB64)

	_, otherPubB64, _ := GenerateKeyPair()
	otherPub, _ := ParsePublicKey(otherPubB64)

	params := map[string]string{
		"pid":          "1001",
		"type":         "wxpay",
		"out_trade_no": "ORDER_20261230_001",
		"money":        "10.00",
		"name":         "测试商品",
		"timestamp":    "1798608900",
	}
	content := SignContent(params)
	sig, err := RSASign(content, priv)
	if err != nil {
		t.Fatalf("RSASign failed: %v", err)
	}
	if !RSAVerify(content, sig, pub) {
		t.Fatalf("RSAVerify failed for valid signature")
	}

	// Tampered parameter must fail verification.
	params["money"] = "0.01"
	if RSAVerify(SignContent(params), sig, pub) {
		t.Fatalf("RSAVerify unexpectedly passed on tampered money")
	}

	// Wrong public key must fail verification.
	if RSAVerify(content, sig, otherPub) {
		t.Fatalf("RSAVerify unexpectedly passed with wrong public key")
	}

	// Corrupted signature bytes (valid base64, flipped byte) must fail verification.
	rawSig, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatalf("DecodeString failed: %v", err)
	}
	rawSig[len(rawSig)-1] ^= 0xFF
	corruptedSig := base64.StdEncoding.EncodeToString(rawSig)
	if RSAVerify(content, corruptedSig, pub) {
		t.Fatalf("RSAVerify unexpectedly passed on corrupted signature")
	}

	// Non-base64 signature string must fail verification.
	if RSAVerify(content, "%%%not-base64%%%", pub) {
		t.Fatalf("RSAVerify unexpectedly passed on non-base64 signature")
	}
}

func TestStringifyPHPRules(t *testing.T) {
	input := map[string]any{
		"str":        "hello",
		"int_zero":   int(0),
		"int_pos":    int(42),
		"int_neg":    int(-1),
		"int64_val":  int64(9876543210),
		"jnum_int":   json.Number("0"),
		"jnum_dec":   json.Number("10.50"),
		"bool_true":  true,
		"bool_false": false,
		"nil_val":    nil,
		"arr_val":    []any{"a", "b"},
		"map_val":    map[string]any{"nested": "x"},
	}

	got := Stringify(input)

	expectedPresent := map[string]string{
		"str":        "hello",
		"int_zero":   "0",
		"int_pos":    "42",
		"int_neg":    "-1",
		"int64_val":  "9876543210",
		"jnum_int":   "0",
		"jnum_dec":   "10.50",
		"bool_true":  "1",
		"bool_false": "",
	}
	for k, want := range expectedPresent {
		v, ok := got[k]
		if !ok {
			t.Fatalf("expected key %q to be present in Stringify result", k)
		}
		if v != want {
			t.Fatalf("Stringify[%q] = %q, want %q", k, v, want)
		}
	}

	for _, omitted := range []string{"nil_val", "arr_val", "map_val"} {
		if _, ok := got[omitted]; ok {
			t.Fatalf("expected key %q to be omitted by Stringify, got %q", omitted, got[omitted])
		}
	}

	// Verify SignContent compatibility: "0" and "1" (true) participate in signing, while "" (false) is skipped.
	sc := SignContent(got)
	if !strings.Contains(sc, "int_zero=0") || !strings.Contains(sc, "bool_true=1") {
		t.Fatalf("expected zero and true to be included in SignContent, got: %s", sc)
	}
	if strings.Contains(sc, "bool_false") {
		t.Fatalf("expected false (empty string) to be skipped in SignContent, got: %s", sc)
	}
}

func TestClientBuildVerifyAndHTTP(t *testing.T) {
	platPrivB64, platPubB64, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair(platform) failed: %v", err)
	}
	mchPrivB64, mchPubB64, err := GenerateKeyPair()
	if err != nil {
		t.Fatalf("GenerateKeyPair(merchant) failed: %v", err)
	}
	platPriv, _ := ParsePrivateKey(platPrivB64)
	mchPub, _ := ParsePublicKey(mchPubB64)

	// Invalid keys in NewClient
	if _, err := NewClient("http://localhost", "1001", "bad_pub", mchPrivB64); err == nil {
		t.Fatalf("expected error for invalid platform public key")
	}
	if _, err := NewClient("http://localhost", "1001", platPubB64, "bad_priv"); err == nil {
		t.Fatalf("expected error for invalid merchant private key")
	}

	// Helper to sign platform data
	platformSignMap := func(m map[string]string, ts int64) map[string]string {
		m["timestamp"] = strconv.FormatInt(ts, 10)
		sig, err := RSASign(SignContent(m), platPriv)
		if err != nil {
			t.Fatalf("platform RSASign failed: %v", err)
		}
		m["sign"] = sig
		m["sign_type"] = "RSA"
		return m
	}

	var tamperResponse bool
	var returnBizErr bool
	var returnEmptyErr bool
	var returnBadJSON bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm failed: %v", err)
		}
		reqMap := make(map[string]string, len(r.PostForm))
		for k := range r.PostForm {
			reqMap[k] = r.PostForm.Get(k)
		}
		if reqMap["pid"] != "1001" || reqMap["sign_type"] != "RSA" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":-1,"msg":"参数缺失"}`))
			return
		}
		if !RSAVerify(SignContent(reqMap), reqMap["sign"], mchPub) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":-1,"msg":"商户请求验签失败"}`))
			return
		}

		if returnBadJSON {
			_, _ = w.Write([]byte(`not-json`))
			return
		}
		if returnEmptyErr {
			_, _ = w.Write([]byte(`{"code":-1}`))
			return
		}
		if returnBizErr {
			_, _ = w.Write([]byte(`{"code":-1,"msg":"订单不存在"}`))
			return
		}

		var resp map[string]any
		switch r.URL.Path {
		case "/api/pay/create":
			resp = map[string]any{
				"code":     0,
				"trade_no": "20261230120000123456",
				"pay_type": "jump",
				"pay_info": "https://pay.example.com/pay/20261230120000123456",
			}
		case "/api/pay/query":
			resp = map[string]any{
				"code":         0,
				"trade_no":     reqMap["trade_no"],
				"out_trade_no": "OUT_001",
				"type":         "wxpay",
				"pid":          "1001",
				"money":        "10.00",
				"real_money":   "10.01",
				"status":       1,
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}

		resp["timestamp"] = strconv.FormatInt(time.Now().Unix(), 10)
		sig, _ := RSASign(SignContent(Stringify(resp)), platPriv)
		resp["sign"] = sig
		resp["sign_type"] = "RSA"

		if tamperResponse {
			if r.URL.Path == "/api/pay/create" {
				resp["pay_info"] = "https://evil.example.com/phishing"
			} else {
				resp["money"] = "9999.00"
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	client, err := NewClient(srv.URL, "1001", platPubB64, mchPrivB64)
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	attachTestServer(t, srv, client.HTTP)

	// 1. Test BuildRequestParam & GetPayLink
	orig := map[string]string{
		"type":         "wxpay",
		"out_trade_no": "OUT_001",
		"money":        "10.00",
		"name":         "测试订单",
	}
	vals, err := client.BuildRequestParam(orig)
	if err != nil {
		t.Fatalf("BuildRequestParam failed: %v", err)
	}
	if _, mutated := orig["sign"]; mutated {
		t.Fatalf("BuildRequestParam must not mutate caller map")
	}
	if vals.Get("pid") != "1001" || vals.Get("sign_type") != "RSA" || vals.Get("timestamp") == "" || vals.Get("sign") == "" {
		t.Fatalf("BuildRequestParam missing required fields: %v", vals)
	}
	builtMap := make(map[string]string, len(vals))
	for k := range vals {
		builtMap[k] = vals.Get(k)
	}
	if !RSAVerify(SignContent(builtMap), builtMap["sign"], mchPub) {
		t.Fatalf("BuildRequestParam signature failed verification with merchant public key")
	}
	payLink, err := client.GetPayLink(orig)
	if err != nil || !strings.HasPrefix(payLink, srv.URL+"/api/pay/submit?") {
		t.Fatalf("GetPayLink unexpected result: %q, err=%v", payLink, err)
	}

	// 2. Test Client.Verify boundaries (normal timestamp vs > ±300s vs missing sign_type)
	now := time.Now().Unix()
	validData := platformSignMap(map[string]string{
		"pid":          "1001",
		"trade_no":     "T001",
		"trade_status": "TRADE_SUCCESS",
		"money":        "10.00",
	}, now)
	if !client.Verify(validData) {
		t.Fatalf("Verify failed on valid fresh payload")
	}
	uv := url.Values{}
	for k, v := range validData {
		uv.Set(k, v)
	}
	if !client.VerifyValues(uv) {
		t.Fatalf("VerifyValues failed on valid fresh url.Values")
	}

	withinWindow := platformSignMap(map[string]string{"pid": "1001", "money": "10.00"}, now-295)
	if !client.Verify(withinWindow) {
		t.Fatalf("Verify failed on timestamp within -295s window")
	}

	expiredPast := platformSignMap(map[string]string{"pid": "1001", "money": "10.00"}, now-305)
	if client.Verify(expiredPast) {
		t.Fatalf("Verify unexpectedly passed on expired timestamp (-305s)")
	}

	expiredFuture := platformSignMap(map[string]string{"pid": "1001", "money": "10.00"}, now+305)
	if client.Verify(expiredFuture) {
		t.Fatalf("Verify unexpectedly passed on future timestamp (+305s)")
	}

	missingSignType := make(map[string]string, len(validData))
	for k, v := range validData {
		missingSignType[k] = v
	}
	delete(missingSignType, "sign_type")
	if client.Verify(missingSignType) {
		t.Fatalf("Verify unexpectedly passed when sign_type is missing")
	}

	wrongSignType := make(map[string]string, len(validData))
	for k, v := range validData {
		wrongSignType[k] = v
	}
	wrongSignType["sign_type"] = "MD5"
	if client.Verify(wrongSignType) {
		t.Fatalf("Verify unexpectedly passed when sign_type is MD5")
	}

	if client.Verify(nil) || client.Verify(map[string]string{}) {
		t.Fatalf("Verify unexpectedly passed on empty map")
	}
	badTimestamp := make(map[string]string, len(validData))
	for k, v := range validData {
		badTimestamp[k] = v
	}
	badTimestamp["timestamp"] = "not-a-number"
	if client.Verify(badTimestamp) {
		t.Fatalf("Verify unexpectedly passed on non-numeric timestamp")
	}

	// 3. Test APIPay & QueryOrder normal signed responses
	createRes, err := client.APIPay(orig)
	if err != nil {
		t.Fatalf("APIPay failed: %v", err)
	}
	if createRes["trade_no"] != "20261230120000123456" || createRes["pay_type"] != "jump" {
		t.Fatalf("APIPay unexpected response: %v", createRes)
	}

	queryRes, err := client.QueryOrder("20261230120000123456")
	if err != nil {
		t.Fatalf("QueryOrder failed: %v", err)
	}
	if queryRes["status"] != "1" || queryRes["money"] != "10.00" || queryRes["real_money"] != "10.01" {
		t.Fatalf("QueryOrder unexpected response: %v", queryRes)
	}
	if !client.OrderStatus("20261230120000123456") {
		t.Fatalf("expected OrderStatus to be true")
	}

	// 4. Test APIPay & QueryOrder tampered responses -> verification failure
	tamperResponse = true
	if _, err := client.APIPay(orig); err == nil || !strings.Contains(err.Error(), "验签失败") {
		t.Fatalf("expected APIPay signature verification error on tampered response, got: %v", err)
	}
	if _, err := client.QueryOrder("20261230120000123456"); err == nil || !strings.Contains(err.Error(), "验签失败") {
		t.Fatalf("expected QueryOrder signature verification error on tampered response, got: %v", err)
	}

	// 5. Test business error response (code = -1), empty msg error, and malformed JSON
	tamperResponse = false
	returnBizErr = true
	if _, err := client.QueryOrder("NOT_EXIST"); err == nil || err.Error() != "订单不存在" {
		t.Fatalf("expected business error '订单不存在', got: %v", err)
	}
	if client.OrderStatus("NOT_EXIST") {
		t.Fatalf("expected OrderStatus false on error")
	}
	returnBizErr = false
	returnEmptyErr = true
	if _, err := client.QueryOrder("EMPTY_ERR"); err == nil || err.Error() != "请求失败" {
		t.Fatalf("expected fallback error '请求失败', got: %v", err)
	}
	returnEmptyErr = false
	returnBadJSON = true
	if _, err := client.QueryOrder("BAD_JSON"); err == nil || err.Error() != "请求失败" {
		t.Fatalf("expected JSON decode error '请求失败', got: %v", err)
	}
}

var _ *rsa.PrivateKey
