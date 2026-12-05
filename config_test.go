package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// clearConfigEnv 清空全部 AGENT_MATRIX_* 环境变量，
// 保证用例只看到自己设置的值，不受宿主环境干扰。
func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"AGENT_MATRIX_DB",
		"AGENT_MATRIX_ADDR",
		"AGENT_MATRIX_BASE_URL",
		"AGENT_MATRIX_ADMIN_TOKEN",
		"AGENT_MATRIX_ONLINE_TIMEOUT",
		"AGENT_MATRIX_ATTACH_DIR",
		"AGENT_MATRIX_TRUST_PROXY",
	} {
		t.Setenv(k, "")
	}
}

// TestLoadConfigDefaults 验证未设置环境变量时的默认配置。
func TestLoadConfigDefaults(t *testing.T) {
	clearConfigEnv(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("默认配置不应报错: %v", err)
	}
	if cfg.Addr != ":26817" {
		t.Fatalf("Addr = %q，期望 :26817", cfg.Addr)
	}
	if cfg.DBPath != "./agent-matrix.db" {
		t.Fatalf("DBPath = %q，期望 ./agent-matrix.db", cfg.DBPath)
	}
	if cfg.BaseURL != "http://localhost:26817" {
		t.Fatalf("BaseURL = %q，期望 http://localhost:26817", cfg.BaseURL)
	}
	if cfg.AdminToken != "" {
		t.Fatalf("AdminToken = %q，期望空", cfg.AdminToken)
	}
	if cfg.OnlineTimeout != 3*time.Minute {
		t.Fatalf("OnlineTimeout = %s，期望 3m", cfg.OnlineTimeout)
	}
	if want := filepath.Join("attachments"); cfg.AttachDir != want {
		t.Fatalf("AttachDir = %q，期望 %q", cfg.AttachDir, want)
	}
	if cfg.TrustProxy != "auto" {
		t.Fatalf("TrustProxy = %q，期望 auto", cfg.TrustProxy)
	}
}

// TestLoadConfigEnvOverrides 验证环境变量覆盖默认值，且 BaseURL 去掉尾部斜杠、
// TrustProxy 归一化为小写。
func TestLoadConfigEnvOverrides(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AGENT_MATRIX_ADDR", "127.0.0.1:9999")
	t.Setenv("AGENT_MATRIX_DB", "/var/lib/am/matrix.db")
	t.Setenv("AGENT_MATRIX_BASE_URL", "https://matrix.example.com/")
	t.Setenv("AGENT_MATRIX_ADMIN_TOKEN", "env-admin-token")
	t.Setenv("AGENT_MATRIX_ONLINE_TIMEOUT", "90s")
	t.Setenv("AGENT_MATRIX_TRUST_PROXY", "TRUE")
	t.Setenv("AGENT_MATRIX_ATTACH_DIR", "/var/lib/am/attach")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9999" {
		t.Fatalf("Addr = %q", cfg.Addr)
	}
	if cfg.DBPath != "/var/lib/am/matrix.db" {
		t.Fatalf("DBPath = %q", cfg.DBPath)
	}
	if cfg.BaseURL != "https://matrix.example.com" {
		t.Fatalf("BaseURL = %q，期望去掉尾部斜杠", cfg.BaseURL)
	}
	if cfg.AdminToken != "env-admin-token" {
		t.Fatalf("AdminToken = %q", cfg.AdminToken)
	}
	if cfg.OnlineTimeout != 90*time.Second {
		t.Fatalf("OnlineTimeout = %s，期望 90s", cfg.OnlineTimeout)
	}
	if cfg.AttachDir != "/var/lib/am/attach" {
		t.Fatalf("AttachDir = %q", cfg.AttachDir)
	}
	if cfg.TrustProxy != "true" {
		t.Fatalf("TrustProxy = %q，期望小写 true", cfg.TrustProxy)
	}
}

// TestLoadConfigAttachDirFollowsDBPath 验证未显式配置附件目录时，
// 附件目录跟随数据库文件所在目录。
func TestLoadConfigAttachDirFollowsDBPath(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AGENT_MATRIX_DB", "/var/lib/am/matrix.db")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	if want := filepath.Join("/var/lib/am", "attachments"); cfg.AttachDir != want {
		t.Fatalf("AttachDir = %q，期望 %q", cfg.AttachDir, want)
	}
}

// TestLoadConfigInvalidValues 验证非法在线超时与非法反代信任策略被拒绝启动。
func TestLoadConfigInvalidValues(t *testing.T) {
	clearConfigEnv(t)

	t.Setenv("AGENT_MATRIX_ONLINE_TIMEOUT", "abc")
	if _, err := loadConfig(); err == nil {
		t.Fatal("非法的在线超时应报错")
	}
	t.Setenv("AGENT_MATRIX_ONLINE_TIMEOUT", "0s")
	if _, err := loadConfig(); err == nil {
		t.Fatal("零值在线超时应报错")
	}
	t.Setenv("AGENT_MATRIX_ONLINE_TIMEOUT", "-1m")
	if _, err := loadConfig(); err == nil {
		t.Fatal("负值在线超时应报错")
	}

	// 在线超时合法后，非法 TrustProxy 仍应被拒
	t.Setenv("AGENT_MATRIX_ONLINE_TIMEOUT", "5m")
	t.Setenv("AGENT_MATRIX_TRUST_PROXY", "maybe")
	if _, err := loadConfig(); err == nil {
		t.Fatal("非法的 TRUST_PROXY 应报错")
	}
	// 只接受 auto / true / false
	for _, ok := range []string{"auto", "true", "false"} {
		t.Setenv("AGENT_MATRIX_TRUST_PROXY", ok)
		if _, err := loadConfig(); err != nil {
			t.Fatalf("TRUST_PROXY=%s 应被接受: %v", ok, err)
		}
	}
}

// TestLoadConfigShortAdminTokenStillLoads 验证过短的管理口令只告警、不阻断启动。
func TestLoadConfigShortAdminTokenStillLoads(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AGENT_MATRIX_ADMIN_TOKEN", "short")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("短口令不应导致启动失败: %v", err)
	}
	if cfg.AdminToken != "short" {
		t.Fatalf("AdminToken = %q，期望 short", cfg.AdminToken)
	}
}

// TestEnvOr 验证 envOr：未设置或为空时回退默认值，设置时取环境变量值。
func TestEnvOr(t *testing.T) {
	const key = "AGENT_MATRIX_TEST_ENVOR_KEY"

	// 真正「未设置」：备份后清除，cleanup 时由 t.Setenv 恢复
	if old, ok := os.LookupEnv(key); ok {
		t.Setenv(key, old)
		os.Unsetenv(key)
	}
	if got := envOr(key, "fallback"); got != "fallback" {
		t.Fatalf("未设置的环境变量应回退默认值，得到 %q", got)
	}

	// 存在但为空：同样回退默认值
	t.Setenv(key, "")
	if got := envOr(key, "fallback"); got != "fallback" {
		t.Fatalf("空值环境变量应回退默认值，得到 %q", got)
	}

	// 有值：环境变量优先
	t.Setenv(key, "value")
	if got := envOr(key, "fallback"); got != "value" {
		t.Fatalf("环境变量应优先生效，得到 %q", got)
	}
}
