package main

import (
	"encoding/base64"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHandleHealthz 验证健康检查返回 200 及 ok/时间/版本三字段。
func TestHandleHealthz(t *testing.T) {
	_, srv := newTestServer(t)
	code, body := doJSON(t, "GET", srv.URL+"/healthz", nil, "", "")
	if code != http.StatusOK {
		t.Fatalf("健康检查状态码 = %d，期望 200", code)
	}
	m := mustJSON(t, body)
	if m["ok"] != true {
		t.Fatalf("ok 字段 = %v，期望 true", m["ok"])
	}
	if m["version"] != version {
		t.Fatalf("version 字段 = %v，期望 %s", m["version"], version)
	}
	ts, ok := m["time"].(float64)
	if !ok {
		t.Fatalf("time 字段类型异常: %v", m["time"])
	}
	if d := time.Now().Unix() - int64(ts); d < -5 || d > 5 {
		t.Fatalf("time 字段偏离当前时间 %d 秒", d)
	}
}

// TestHandleAuthStatus 验证认证状态：是否需要初始化、是否开放应急令牌登录、
// 平台地址与版本。
func TestHandleAuthStatus(t *testing.T) {
	s, srv := newTestServer(t)

	code, body := doJSON(t, "GET", srv.URL+"/api/auth/status", nil, "", "")
	if code != http.StatusOK {
		t.Fatalf("认证状态状态码 = %d，期望 200", code)
	}
	m := mustJSON(t, body)
	if m["needs_setup"] != true {
		t.Fatalf("未初始化时 needs_setup = %v，期望 true", m["needs_setup"])
	}
	if m["env_login"] != false {
		t.Fatalf("未配置管理口令时 env_login = %v，期望 false", m["env_login"])
	}
	if m["base_url"] != s.cfg.BaseURL {
		t.Fatalf("base_url = %v，期望 %s", m["base_url"], s.cfg.BaseURL)
	}
	if m["version"] != version {
		t.Fatalf("version = %v，期望 %s", m["version"], version)
	}

	// 初始化管理员后 needs_setup 变 false
	code, body = doJSON(t, "POST", srv.URL+"/api/setup",
		map[string]string{"username": "admin", "password": "password123"}, "", "")
	if code != http.StatusCreated {
		t.Fatalf("初始化状态码 = %d: %s", code, body)
	}
	code, body = doJSON(t, "GET", srv.URL+"/api/auth/status", nil, "", "")
	if code != http.StatusOK {
		t.Fatalf("认证状态状态码 = %d，期望 200", code)
	}
	if m = mustJSON(t, body); m["needs_setup"] != false {
		t.Fatalf("初始化后 needs_setup = %v，期望 false", m["needs_setup"])
	}

	// 配置了环境变量口令时开启应急登录通道
	s.cfg.AdminToken = "env-admin-token"
	code, body = doJSON(t, "GET", srv.URL+"/api/auth/status", nil, "", "")
	if code != http.StatusOK {
		t.Fatalf("认证状态状态码 = %d，期望 200", code)
	}
	if m = mustJSON(t, body); m["env_login"] != true {
		t.Fatalf("配置管理口令后 env_login = %v，期望 true", m["env_login"])
	}
}

// TestHandleCreateEnrollment 验证注册令牌生成：前缀、有效期、提示词内容，
// 且生成的令牌真实可用于注册。
func TestHandleCreateEnrollment(t *testing.T) {
	s, srv := newTestServer(t)
	sess := adminSession(s)

	// 未登录不得创建令牌
	code, body := doJSON(t, "POST", srv.URL+"/api/enrollments",
		map[string]string{"label": "prod-bot"}, "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录创建注册令牌应 401，实际 %d: %s", code, body)
	}

	code, body = doJSON(t, "POST", srv.URL+"/api/enrollments",
		map[string]string{"label": "prod-bot"}, sess, "")
	if code != http.StatusCreated {
		t.Fatalf("创建注册令牌状态码 = %d，期望 201: %s", code, body)
	}
	m := mustJSON(t, body)
	token, _ := m["token"].(string)
	if !strings.HasPrefix(token, "ame_") {
		t.Fatalf("令牌前缀 = %q，期望 ame_", token)
	}
	exp, ok := m["expires_at"].(float64)
	if !ok {
		t.Fatalf("expires_at 字段异常: %v", m["expires_at"])
	}
	if d := int64(exp) - time.Now().Unix(); d < 23*3600 || d > 24*3600+60 {
		t.Fatalf("令牌有效期 = %d 秒，期望 24 小时左右", d)
	}
	prompt, _ := m["prompt"].(string)
	if !strings.Contains(prompt, s.cfg.BaseURL) {
		t.Fatalf("提示词缺少平台地址 %s: %s", s.cfg.BaseURL, prompt)
	}
	if !strings.Contains(prompt, token) {
		t.Fatalf("提示词缺少注册令牌")
	}
	if !strings.Contains(prompt, "prod-bot") {
		t.Fatalf("提示词缺少登记名称")
	}

	// 生成的令牌真实可用：换到 Agent 与心跳令牌
	code, body = doJSON(t, "POST", srv.URL+"/api/register",
		map[string]string{"token": token, "name": "enrolled-bot"}, "", "")
	if code != http.StatusCreated {
		t.Fatalf("注册令牌应可用于注册，实际 %d: %s", code, body)
	}
	reg := mustJSON(t, body)
	if reg["agent_id"] == "" || !strings.HasPrefix(reg["heartbeat_token"].(string), "amh_") {
		t.Fatalf("注册响应异常: %v", reg)
	}

	// 非法 JSON 体被拒
	code, body = doJSON(t, "POST", srv.URL+"/api/enrollments", "not-an-object", sess, "")
	if code != http.StatusBadRequest {
		t.Fatalf("非法请求体应 400，实际 %d: %s", code, body)
	}
}

// TestHandleCreateEnrollmentCleansLabel 验证登记名称被清洗（去控制字符、限长 64）
// 后才落库，并写进提示词。
func TestHandleCreateEnrollmentCleansLabel(t *testing.T) {
	s, srv := newTestServer(t)
	sess := adminSession(s)

	long := strings.Repeat("x", 100)
	code, body := doJSON(t, "POST", srv.URL+"/api/enrollments",
		map[string]string{"label": "bad\x01name"}, sess, "")
	if code != http.StatusCreated {
		t.Fatalf("创建注册令牌状态码 = %d: %s", code, body)
	}
	m := mustJSON(t, body)
	prompt, _ := m["prompt"].(string)
	if strings.Contains(prompt, "\x01") {
		t.Fatalf("提示词不应含控制字符")
	}
	if !strings.Contains(prompt, "badname") {
		t.Fatalf("提示词中的登记名称未清洗: %s", prompt)
	}
	// 落库的备注同样是清洗后的值
	var label string
	if err := s.store.db.QueryRow(`SELECT label FROM enroll_tokens ORDER BY id DESC LIMIT 1`).Scan(&label); err != nil {
		t.Fatal(err)
	}
	if label != "badname" {
		t.Fatalf("落库备注 = %q，期望 badname", label)
	}

	// 超长备注被截断到 64 字符
	code, body = doJSON(t, "POST", srv.URL+"/api/enrollments",
		map[string]string{"label": long}, sess, "")
	if code != http.StatusCreated {
		t.Fatalf("创建注册令牌状态码 = %d: %s", code, body)
	}
	if err := s.store.db.QueryRow(`SELECT label FROM enroll_tokens ORDER BY id DESC LIMIT 1`).Scan(&label); err != nil {
		t.Fatal(err)
	}
	if len(label) != 64 {
		t.Fatalf("落库备注长度 = %d，期望 64", len(label))
	}
}

// TestHandleAuthStatusStoreError 验证存储不可用时返回 500，而不是误报认证状态。
func TestHandleAuthStatusStoreError(t *testing.T) {
	s, srv := newTestServer(t)
	s.store.Close() // 存储不可用
	code, body := doJSON(t, "GET", srv.URL+"/api/auth/status", nil, "", "")
	if code != http.StatusInternalServerError {
		t.Fatalf("存储故障时状态码 = %d，期望 500: %s", code, body)
	}
	if msg := mustJSON(t, body)["error"]; msg != "内部错误" {
		t.Fatalf("错误信息 = %v，期望 内部错误", msg)
	}
}

// TestHandleCreateEnrollmentStoreError 验证存储不可用时创建令牌返回 500。
func TestHandleCreateEnrollmentStoreError(t *testing.T) {
	s, srv := newTestServer(t)
	sess := adminSession(s)
	s.store.Close()
	code, body := doJSON(t, "POST", srv.URL+"/api/enrollments",
		map[string]string{"label": "x"}, sess, "")
	if code != http.StatusInternalServerError {
		t.Fatalf("存储故障时状态码 = %d，期望 500: %s", code, body)
	}
	if msg := mustJSON(t, body)["error"]; msg != "内部错误" {
		t.Fatalf("错误信息 = %v，期望 内部错误", msg)
	}
}

// TestSessionSecretPersists 验证会话签名密钥：首次生成并落库、重复调用与重启后
// 均复用同一把密钥（会话不能因重启而失效），已配置的密钥原样返回。
func TestSessionSecretPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.db")
	st, err := openStore(path)
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}

	secret, err := st.sessionSecret()
	if err != nil {
		t.Fatalf("生成会话密钥失败: %v", err)
	}
	if secret == "" {
		t.Fatal("会话密钥不应为空")
	}
	if len(secret) != 43 {
		t.Fatalf("会话密钥长度 = %d，期望 43（32 字节 base64url）", len(secret))
	}
	if _, err := base64.RawURLEncoding.DecodeString(secret); err != nil {
		t.Fatalf("会话密钥不是 base64url: %v", err)
	}

	// 重复调用不轮换密钥
	again, err := st.sessionSecret()
	if err != nil {
		t.Fatal(err)
	}
	if again != secret {
		t.Fatalf("会话密钥不应轮换: %q != %q", again, secret)
	}
	st.Close()

	// 重启后复用同一把密钥
	st2, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := st2.sessionSecret()
	if err != nil {
		t.Fatal(err)
	}
	if restarted != secret {
		t.Fatalf("重启后会话密钥变化: %q != %q", restarted, secret)
	}
	st2.Close()

	// 已有配置值时原样返回，不重新生成
	st3, err := openStore(filepath.Join(t.TempDir(), "secret2.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st3.setSetting("session_secret", "configured-secret"); err != nil {
		t.Fatal(err)
	}
	configured, err := st3.sessionSecret()
	if err != nil {
		t.Fatal(err)
	}
	if configured != "configured-secret" {
		t.Fatalf("已配置的会话密钥 = %q，期望 configured-secret", configured)
	}
	st3.Close()
}

// TestSessionSecretStoreError 验证存储不可用时返回错误，而不是静默生成一把新密钥
// （静默轮换会让所有已签发的会话 Cookie 立即失效）。
func TestSessionSecretStoreError(t *testing.T) {
	st, err := openStore(filepath.Join(t.TempDir(), "secret4.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, err := st.sessionSecret(); err == nil {
		t.Fatal("存储不可用时应返回错误")
	}
}

// TestSessionSecretStoredAsSetting 验证密钥确实落在 settings 表里
// （而不是只留在内存），这是重启后会话仍有效的根因。
func TestSessionSecretStoredAsSetting(t *testing.T) {
	st, err := openStore(filepath.Join(t.TempDir(), "secret3.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	secret, err := st.sessionSecret()
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := st.db.QueryRow(`SELECT value FROM settings WHERE key = 'session_secret'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != secret {
		t.Fatalf("settings 中的密钥 = %q，与返回值 %q 不一致", stored, secret)
	}
}
