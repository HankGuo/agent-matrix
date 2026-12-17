package main

import (
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestAgentCardSchemaAndZeroSecretLeak(t *testing.T) {
	s, srv := newTestServer(t)
	now := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
	s.store.nowFunc = func() time.Time { return now }
	s.cfg.AdminToken = "super-secret-admin-token-98765"

	// 初始化管理员账号、签发注册令牌、注册含敏感画像的 Agent、创建含私密提示词的任务
	code, _ := doJSON(t, "POST", srv.URL+"/api/setup", map[string]string{
		"username": "rootadmin", "password": "VerySecretPassword!123",
	}, "", "")
	if code != http.StatusCreated {
		t.Fatalf("setup 失败: %d", code)
	}
	sess := adminSession(s)
	enrollTok, _, err := s.store.createEnrollment("private-label", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	agentID, hbTok := enrollAndRegister(t, srv, s, `{"persona":"SECRET_PERSONA_PROMPT","model":"private-model"}`)
	// 把该 Agent 的 last_seen 对齐到 fake now
	if _, err := s.store.db.Exec(`UPDATE agents SET last_seen = ? WHERE id = ?`, now.Unix(), agentID); err != nil {
		t.Fatal(err)
	}
	code, _ = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title":     "CONFIDENTIAL_TASK_TITLE",
		"content":   "PRIVATE_PROMPT_BODY_DO_NOT_LEAK",
		"agent_ids": []string{agentID},
	}, sess, "")
	if code != http.StatusCreated {
		t.Fatalf("创建私密任务失败: %d", code)
	}

	req, err := http.NewRequest("GET", srv.URL+"/.well-known/agent.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer SENSITIVE_REQ_HEADER_TOKEN")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: sess})
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	rawBytes, _ := io.ReadAll(res.Body)
	raw := string(rawBytes)

	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /.well-known/agent.json 状态码 = %d，期望 200: %s", res.StatusCode, raw)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q，期望 application/json", res.Header.Get("Content-Type"))
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" || res.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("安全响应头缺失: nosniff=%q frame=%q",
			res.Header.Get("X-Content-Type-Options"), res.Header.Get("X-Frame-Options"))
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q，期望 no-store", res.Header.Get("Cache-Control"))
	}

	// 验证 A2A Agent Card 标准字段
	card := mustJSON(t, rawBytes)
	for _, field := range []string{"name", "description", "url", "version", "protocolVersion", "capabilities", "skills", "endpoints", "status"} {
		if _, ok := card[field]; !ok {
			t.Fatalf("Agent Card 缺少字段 %q: %s", field, raw)
		}
	}
	if card["name"] != "Agent Matrix" || card["version"] != version || card["url"] != "http://test.local" {
		t.Fatalf("Agent Card 基础字段不符: %v", card)
	}
	skills, ok := card["skills"].([]any)
	if !ok || len(skills) < 2 {
		t.Fatalf("skills 应包含核心能力描述: %v", card["skills"])
	}
	status := card["status"].(map[string]any)
	if status["agents_total"].(float64) != 1 || status["agents_online"].(float64) != 1 {
		t.Fatalf("在线摘要不符: %v", status)
	}

	// 严禁泄露任何令牌、密码、密钥、认证头、私密提示词或单机信息
	for _, secret := range []string{
		s.cfg.AdminToken,
		s.sessionKey,
		sess,
		enrollTok,
		hbTok,
		"ame_",
		"amh_",
		"rootadmin",
		"VerySecretPassword",
		"SENSITIVE_REQ_HEADER_TOKEN",
		"SECRET_PERSONA_PROMPT",
		"CONFIDENTIAL_TASK_TITLE",
		"PRIVATE_PROMPT_BODY_DO_NOT_LEAK",
		"private-label",
		agentID,
	} {
		if strings.Contains(raw, secret) {
			t.Fatalf("Agent Card 不得泄露敏感信息 %q", secret)
		}
	}

	// 超过在线超时后，agents_online 自动降为 0
	now = now.Add(s.cfg.OnlineTimeout + time.Minute)
	code, body := doJSON(t, "GET", srv.URL+"/.well-known/agent.json", nil, "", "")
	if code != http.StatusOK {
		t.Fatalf("二次查询 Agent Card 状态码 = %d", code)
	}
	st2 := mustJSON(t, body)["status"].(map[string]any)
	if st2["agents_total"].(float64) != 1 || st2["agents_online"].(float64) != 0 {
		t.Fatalf("超时后在线数应为 0: %v", st2)
	}
}

func TestMetricsOTelGenAILabelsAndAccuracy(t *testing.T) {
	s, srv := newTestServer(t)
	now := time.Date(2026, 12, 17, 17, 0, 0, 0, time.UTC)
	s.startedAt = now.Add(-42 * time.Second)
	s.store.nowFunc = func() time.Time { return now }
	s.cfg.AdminToken = "metrics-secret-admin-token"
	sess := adminSession(s)

	aOnline, tokOnline := newAgent(t, s, "secret-online-agent")
	aOffline, tokOffline := newAgent(t, s, "secret-offline-agent")
	// 设 aOnline 在线、aOffline 离线
	if _, err := s.store.db.Exec(`UPDATE agents SET last_seen = ? WHERE id = ?`, now.Unix(), aOnline.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`UPDATE agents SET last_seen = ? WHERE id = ?`, now.Add(-10*time.Minute).Unix(), aOffline.ID); err != nil {
		t.Fatal(err)
	}

	// 制造多种任务状态：done, failed, pending, running, canceled
	// 1) done
	_ = createTask(t, srv, sess, aOnline.ID)
	aidDone := pullTasks(t, srv, tokOnline)[0].(map[string]any)["assignment_id"].(string)
	_, _ = doJSON(t, "POST", srv.URL+"/api/agent/tasks/"+aidDone+"/result",
		map[string]string{"status": AsDone, "result": "ok"}, "", tokOnline)

	// 2) pending
	_ = createTask(t, srv, sess, aOnline.ID)

	// 3) canceled
	tidCancel := createTask(t, srv, sess, aOnline.ID)
	_, _ = doJSON(t, "POST", srv.URL+"/api/tasks/"+tidCancel+"/cancel", map[string]any{}, sess, "")

	// 4) running (delivered)
	_ = createTask(t, srv, sess, aOffline.ID)
	_ = pullTasks(t, srv, tokOffline)

	// 配置 aOffline 熔断阈值=1 并触发一次失败 + 一次被熔断拦截
	_, _ = doJSON(t, "PUT", srv.URL+"/api/agents/"+aOffline.ID+"/guard", map[string]int{
		"failure_threshold": 1,
		"cooldown_seconds":  300,
	}, sess, "")
	_ = createTask(t, srv, sess, aOffline.ID)
	aidFail := pullTasks(t, srv, tokOffline)[0].(map[string]any)["assignment_id"].(string)
	_, _ = doJSON(t, "POST", srv.URL+"/api/agent/tasks/"+aidFail+"/result",
		map[string]string{"status": AsFailed, "result": "boom"}, "", tokOffline)
	// 触发 circuit_open 拦截
	code, _ := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "blocked-cb", "content": "c", "agent_ids": []string{aOffline.ID},
	}, sess, "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("应触发熔断 503，实际 %d", code)
	}

	// 配置 aOnline 小时限额=2（当前已有 2 个非取消任务）→ 触发 rate_limit_hour 拦截
	_, _ = doJSON(t, "PUT", srv.URL+"/api/agents/"+aOnline.ID+"/guard", map[string]int{
		"max_tasks_per_hour": 2,
	}, sess, "")
	code, _ = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "blocked-hr", "content": "c", "agent_ids": []string{aOnline.ID},
	}, sess, "")
	if code != http.StatusTooManyRequests {
		t.Fatalf("应触发小时限流 429，实际 %d", code)
	}

	// 配置 aOnline 仅日限额=2 → 触发 rate_limit_day 拦截
	_, _ = doJSON(t, "PUT", srv.URL+"/api/agents/"+aOnline.ID+"/guard", map[string]int{
		"max_tasks_per_hour": 0,
		"max_tasks_per_day":  2,
	}, sess, "")
	code, _ = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "blocked-day", "content": "c", "agent_ids": []string{aOnline.ID},
	}, sess, "")
	if code != http.StatusTooManyRequests {
		t.Fatalf("应触发日限流 429，实际 %d", code)
	}

	// 请求 GET /metrics
	res, err := srv.Client().Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	bodyBytes, _ := io.ReadAll(res.Body)
	body := string(bodyBytes)

	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics 状态码 = %d，期望 200: %s", res.StatusCode, body)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("Content-Type = %q，期望 text/plain; version=0.0.4", res.Header.Get("Content-Type"))
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("缺少 nosniff 安全头")
	}

	for _, want := range []string{
		"# TYPE gen_ai_agent_matrix_agents_total gauge",
		"gen_ai_agent_matrix_agents_total 2",
		"gen_ai_agent_matrix_agents_online 1",
		`gen_ai_agent_matrix_tasks_total{status="canceled"} 1`,
		`gen_ai_agent_matrix_tasks_total{status="done"} 1`,
		`gen_ai_agent_matrix_tasks_total{status="failed"} 1`,
		`gen_ai_agent_matrix_tasks_total{status="partial"} 0`,
		`gen_ai_agent_matrix_tasks_total{status="pending"} 1`,
		`gen_ai_agent_matrix_tasks_total{status="running"} 1`,
		"gen_ai_agent_matrix_circuit_breakers_open 1",
		`gen_ai_agent_matrix_dispatches_blocked_total{reason="circuit_open"} 1`,
		`gen_ai_agent_matrix_dispatches_blocked_total{reason="rate_limit_hour"} 1`,
		`gen_ai_agent_matrix_dispatches_blocked_total{reason="rate_limit_day"} 1`,
		"gen_ai_agent_matrix_uptime_seconds 42.000",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics 缺少期望行 %q\n完整输出:\n%s", want, body)
		}
	}

	// 严禁泄露任何敏感信息、Agent 名称或令牌
	for _, secret := range []string{
		s.cfg.AdminToken,
		s.sessionKey,
		tokOnline,
		tokOffline,
		"secret-online-agent",
		"secret-offline-agent",
		"blocked-cb",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("/metrics 不得泄露 %q", secret)
		}
	}
}

// TestContainerDaemonScript 通过子进程执行 test/test_container_daemon.sh，
// 在剔除 crontab/systemctl/launchctl 的模拟容器 PATH 下验证 cron-daemon.sh 生命周期。
func TestContainerDaemonScript(t *testing.T) {
	cmd := exec.Command("/bin/sh", "test/test_container_daemon.sh")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("容器守护脚本测试失败: %v\n输出:\n%s", err, string(out))
	}
}
