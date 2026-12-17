package main

import (
	"database/sql"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func intPtr(v int) *int { return &v }

func TestGuardAuthAndValidation(t *testing.T) {
	s, srv := newTestServer(t)
	a, _ := newAgent(t, s, "worker-alpha")
	sess := adminSession(s)

	// 未登录访问所有保护策略接口均返回 401
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/guard/default", nil},
		{"PUT", "/api/guard/default", map[string]int{"max_tasks_per_hour": 5}},
		{"GET", "/api/agents/" + a.ID + "/guard", nil},
		{"PUT", "/api/agents/" + a.ID + "/guard", map[string]int{"max_tasks_per_hour": 5}},
		{"POST", "/api/agents/" + a.ID + "/guard/reset", map[string]any{}},
	} {
		code, body := doJSON(t, tc.method, srv.URL+tc.path, tc.body, "", "")
		if code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未登录应 401，实际 %d: %s", tc.method, tc.path, code, body)
		}
	}

	// 不存在的 Agent 返回 404
	if code, _ := doJSON(t, "GET", srv.URL+"/api/agents/does-not-exist/guard", nil, sess, ""); code != http.StatusNotFound {
		t.Fatalf("不存在的 Agent GET guard 应 404，实际 %d", code)
	}
	if code, _ := doJSON(t, "PUT", srv.URL+"/api/agents/does-not-exist/guard",
		map[string]int{"max_tasks_per_hour": 5}, sess, ""); code != http.StatusNotFound {
		t.Fatalf("不存在的 Agent PUT guard 应 404，实际 %d", code)
	}
	if code, _ := doJSON(t, "POST", srv.URL+"/api/agents/does-not-exist/guard/reset",
		map[string]any{}, sess, ""); code != http.StatusNotFound {
		t.Fatalf("不存在的 Agent reset 应 404，实际 %d", code)
	}

	// 负数与超大值返回 400
	for _, bad := range []map[string]int{
		{"max_tasks_per_hour": -1},
		{"max_tasks_per_day": -5},
		{"failure_threshold": -2},
		{"cooldown_seconds": -10},
		{"max_tasks_per_hour": guardLimitMax + 1},
	} {
		if code, body := doJSON(t, "PUT", srv.URL+"/api/agents/"+a.Name+"/guard", bad, sess, ""); code != http.StatusBadRequest {
			t.Fatalf("非法策略 %v 应 400，实际 %d: %s", bad, code, body)
		}
	}

	// 同时支持按 name 和按 id 读写
	code, body := doJSON(t, "PUT", srv.URL+"/api/agents/"+a.Name+"/guard", map[string]int{
		"max_tasks_per_hour": 12,
		"max_tasks_per_day":  100,
		"failure_threshold":  3,
		"cooldown_seconds":   120,
	}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("按名称更新保护策略应 200，实际 %d: %s", code, body)
	}
	got := mustJSON(t, body)
	if got["agent_id"] != a.ID || got["agent_name"] != a.Name {
		t.Fatalf("返回 Agent 身份不符: %v", got)
	}
	if got["max_tasks_per_hour"].(float64) != 12 || got["failure_threshold"].(float64) != 3 || got["state"] != CircuitClosed {
		t.Fatalf("策略内容不符: %v", got)
	}

	code, body = doJSON(t, "GET", srv.URL+"/api/agents/"+a.ID+"/guard", nil, sess, "")
	if code != http.StatusOK {
		t.Fatalf("按 ID 查询保护策略应 200，实际 %d: %s", code, body)
	}
	if mustJSON(t, body)["max_tasks_per_day"].(float64) != 100 {
		t.Fatalf("按 ID 读取结果不符: %s", body)
	}

	// GET /api/agents 兼容附带 guard 状态视图
	code, body = doJSON(t, "GET", srv.URL+"/api/agents", nil, sess, "")
	if code != http.StatusOK {
		t.Fatalf("查询 Agent 列表应 200，实际 %d: %s", code, body)
	}
	agents := mustJSON(t, body)["agents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("期望 1 个 Agent，实际 %d", len(agents))
	}
	g, ok := agents[0].(map[string]any)["guard"].(map[string]any)
	if !ok || g["state"] != CircuitClosed || g["max_tasks_per_hour"].(float64) != 12 {
		t.Fatalf("Agent 列表应包含 guard 状态: %v", agents[0])
	}
}

func TestGuardHourlyAndDailyRateLimits(t *testing.T) {
	s, srv := newTestServer(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	s.store.nowFunc = func() time.Time { return now }

	a, _ := newAgent(t, s, "quota-bot")
	sess := adminSession(s)

	code, body := doJSON(t, "PUT", srv.URL+"/api/agents/"+a.ID+"/guard", map[string]int{
		"max_tasks_per_hour": 2,
		"max_tasks_per_day":  3,
	}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("配置限流策略失败 %d: %s", code, body)
	}

	// 第 1、2 次派发通过
	tid1 := createTask(t, srv, sess, a.ID)
	_ = createTask(t, srv, sess, a.ID)

	// 第 3 次触发小时上限 → 429
	code, body = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "超限任务", "content": "测试每小时限流", "agent_ids": []string{a.ID},
	}, sess, "")
	if code != http.StatusTooManyRequests {
		t.Fatalf("超出每小时限额应 429，实际 %d: %s", code, body)
	}
	errObj := mustJSON(t, body)
	if errObj["code"] != BlockReasonRateLimitHour || errObj["window"] != "1h" {
		t.Fatalf("429 结构化错误不符: %v", errObj)
	}
	if errObj["limit"].(float64) != 2 || errObj["used"].(float64) != 2 {
		t.Fatalf("429 配额数字不符: %v", errObj)
	}

	// 追加轮次同样受限 → 429
	code, body = doJSON(t, "POST", srv.URL+"/api/tasks/"+tid1+"/followup", map[string]any{
		"content": "追加轮次也应被限流",
	}, sess, "")
	if code != http.StatusTooManyRequests {
		t.Fatalf("追加轮次超限应 429，实际 %d: %s", code, body)
	}

	// 前进 61 分钟：小时窗口滚过，第 3 次（当日第 3 次）通过
	now = now.Add(61 * time.Minute)
	_ = createTask(t, srv, sess, a.ID)

	// 第 4 次触发每日上限（3/3）→ 429 rate_limit_day
	code, body = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "超日限任务", "content": "测试每日限流", "agent_ids": []string{a.ID},
	}, sess, "")
	if code != http.StatusTooManyRequests {
		t.Fatalf("超出每日限额应 429，实际 %d: %s", code, body)
	}
	errObj = mustJSON(t, body)
	if errObj["code"] != BlockReasonRateLimitDay || errObj["window"] != "24h" {
		t.Fatalf("日限额错误码不符: %v", errObj)
	}

	// 前进 25 小时：每日窗口滚过，恢复派发
	now = now.Add(25 * time.Hour)
	_ = createTask(t, srv, sess, a.ID)
}

func TestGuardGlobalDefaultAndOverride(t *testing.T) {
	s, srv := newTestServer(t)
	a1, _ := newAgent(t, s, "default-bot")
	a2, _ := newAgent(t, s, "override-bot")
	sess := adminSession(s)

	// 设置全局默认：每小时 1 条
	code, body := doJSON(t, "PUT", srv.URL+"/api/guard/default", map[string]int{
		"max_tasks_per_hour": 1,
		"failure_threshold":  2,
	}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("设置全局策略失败 %d: %s", code, body)
	}

	// a1 继承全局默认：第 2 条被拒
	_ = createTask(t, srv, sess, a1.ID)
	if code, _ := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "t2", "content": "c2", "agent_ids": []string{a1.ID},
	}, sess, ""); code != http.StatusTooManyRequests {
		t.Fatalf("继承全局默认的 Agent 第 2 条应 429，实际 %d", code)
	}

	// a2 显式覆盖 max_tasks_per_hour=0（不限），同时省略 failure_threshold 继承全局 2
	code, body = doJSON(t, "PUT", srv.URL+"/api/agents/"+a2.ID+"/guard", map[string]int{
		"max_tasks_per_hour": 0,
	}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("覆盖策略失败 %d: %s", code, body)
	}
	got := mustJSON(t, body)
	if got["max_tasks_per_hour"].(float64) != 0 || got["failure_threshold"].(float64) != 2 {
		t.Fatalf("覆盖与继承混合结果不符: %v", got)
	}
	_ = createTask(t, srv, sess, a2.ID)
	_ = createTask(t, srv, sess, a2.ID)
}

func TestGuardCircuitBreakerTripSuccessResetAndManualReset(t *testing.T) {
	s, srv := newTestServer(t)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	s.store.nowFunc = func() time.Time { return now }

	a, tok := newAgent(t, s, "breaker-bot")
	sess := adminSession(s)

	code, body := doJSON(t, "PUT", srv.URL+"/api/agents/"+a.Name+"/guard", map[string]int{
		"failure_threshold": 2,
		"cooldown_seconds":  60,
	}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("配置熔断失败 %d: %s", code, body)
	}

	runOne := func(status, result string) {
		t.Helper()
		_ = createTask(t, srv, sess, a.ID)
		pulled := pullTasks(t, srv, tok)
		if len(pulled) != 1 {
			t.Fatalf("期望拉到 1 个任务，实际 %d", len(pulled))
		}
		aid := pulled[0].(map[string]any)["assignment_id"].(string)
		c, b := doJSON(t, "POST", srv.URL+"/api/agent/tasks/"+aid+"/result",
			map[string]string{"status": status, "result": result}, "", tok)
		if c != http.StatusOK {
			t.Fatalf("回写结果失败 %d: %s", c, b)
		}
	}

	// 1 次失败 → 计数 1，未跳闸
	runOne(AsFailed, "exit 1")
	_, body = doJSON(t, "GET", srv.URL+"/api/agents/"+a.ID+"/guard", nil, sess, "")
	g := mustJSON(t, body)
	if g["consecutive_failures"].(float64) != 1 || g["state"] != CircuitClosed {
		t.Fatalf("1 次失败后状态异常: %v", g)
	}

	// 1 次成功 → 连续失败清零
	runOne(AsDone, "ok")
	_, body = doJSON(t, "GET", srv.URL+"/api/agents/"+a.ID+"/guard", nil, sess, "")
	g = mustJSON(t, body)
	if g["consecutive_failures"].(float64) != 0 || g["state"] != CircuitClosed {
		t.Fatalf("成功后应清零连续失败: %v", g)
	}

	// 连续 2 次失败 → 自动跳闸为 open
	runOne(AsFailed, "boom 1")
	runOne(AsFailed, "boom 2")
	_, body = doJSON(t, "GET", srv.URL+"/api/agents/"+a.ID+"/guard", nil, sess, "")
	g = mustJSON(t, body)
	if g["state"] != CircuitOpen || g["consecutive_failures"].(float64) != 2 {
		t.Fatalf("连续 2 次失败应跳闸 open: %v", g)
	}

	// 熔断打开时派发被拒：503 + 结构化原因 + reset_endpoint + Retry-After
	req, _ := http.NewRequest("POST", srv.URL+"/api/tasks",
		strings.NewReader(`{"title":"blocked","content":"should fail","agent_ids":["`+a.ID+`"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: sess})
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("熔断打开应返回 503，实际 %d", res.StatusCode)
	}
	if res.Header.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q，期望 60", res.Header.Get("Retry-After"))
	}

	// 手动复位：熔断关闭、失败计数清零、原策略保留
	code, body = doJSON(t, "POST", srv.URL+"/api/agents/"+a.Name+"/guard/reset", map[string]any{}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("手动复位应 200，实际 %d: %s", code, body)
	}
	g = mustJSON(t, body)
	if g["state"] != CircuitClosed || g["consecutive_failures"].(float64) != 0 || g["failure_threshold"].(float64) != 2 {
		t.Fatalf("复位后状态不符: %v", g)
	}

	// 复位后可以正常派发
	_ = createTask(t, srv, sess, a.ID)
}

func TestGuardCooldownHalfOpenAndRecovery(t *testing.T) {
	s, srv := newTestServer(t)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	s.store.nowFunc = func() time.Time { return now }

	a, tok := newAgent(t, s, "cooldown-bot")
	sess := adminSession(s)

	code, body := doJSON(t, "PUT", srv.URL+"/api/agents/"+a.ID+"/guard", map[string]int{
		"failure_threshold": 1,
		"cooldown_seconds":  60,
	}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("配置策略失败 %d: %s", code, body)
	}

	// 1 次失败即跳闸
	_ = createTask(t, srv, sess, a.ID)
	aid1 := pullTasks(t, srv, tok)[0].(map[string]any)["assignment_id"].(string)
	code, _ = doJSON(t, "POST", srv.URL+"/api/agent/tasks/"+aid1+"/result",
		map[string]string{"status": AsFailed, "result": "err"}, "", tok)
	if code != http.StatusOK {
		t.Fatalf("回写失败 %d", code)
	}

	// 冷却未满 (+30s) → 仍拒绝 503
	now = now.Add(30 * time.Second)
	code, body = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "during cooldown", "content": "nope", "agent_ids": []string{a.ID},
	}, sess, "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("冷却期内应 503，实际 %d: %s", code, body)
	}
	if mustJSON(t, body)["retry_after_seconds"].(float64) != 30 {
		t.Fatalf("剩余冷却时间应为 30s: %s", body)
	}

	// 冷却期满 (+31s，共 61s) → 自动进入 half_open
	now = now.Add(31 * time.Second)
	_, body = doJSON(t, "GET", srv.URL+"/api/agents/"+a.ID+"/guard", nil, sess, "")
	if mustJSON(t, body)["state"] != CircuitHalfOpen {
		t.Fatalf("冷却期满应进入 half_open: %s", body)
	}

	// 放行 1 个试探任务，期间第二个并发派发被拒绝（503）
	_ = createTask(t, srv, sess, a.ID)
	code, body = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "second while probe inflight", "content": "nope", "agent_ids": []string{a.ID},
	}, sess, "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("半开试探任务未结束前第二个派发应 503，实际 %d: %s", code, body)
	}

	// 试探失败 → 立即重新打开熔断器
	aid2 := pullTasks(t, srv, tok)[0].(map[string]any)["assignment_id"].(string)
	_, _ = doJSON(t, "POST", srv.URL+"/api/agent/tasks/"+aid2+"/result",
		map[string]string{"status": AsFailed, "result": "probe failed"}, "", tok)
	code, _ = doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "after failed probe", "content": "nope", "agent_ids": []string{a.ID},
	}, sess, "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("试探失败后应重新熔断 503，实际 %d", code)
	}

	// 再次冷却期满 → 试探成功 → 恢复 closed
	now = now.Add(61 * time.Second)
	_ = createTask(t, srv, sess, a.ID)
	aid3 := pullTasks(t, srv, tok)[0].(map[string]any)["assignment_id"].(string)
	_, _ = doJSON(t, "POST", srv.URL+"/api/agent/tasks/"+aid3+"/result",
		map[string]string{"status": AsDone, "result": "recovered"}, "", tok)

	_, body = doJSON(t, "GET", srv.URL+"/api/agents/"+a.ID+"/guard", nil, sess, "")
	g := mustJSON(t, body)
	if g["state"] != CircuitClosed || g["consecutive_failures"].(float64) != 0 {
		t.Fatalf("试探成功后应恢复 closed: %v", g)
	}
	_ = createTask(t, srv, sess, a.ID)
}

func TestGuardStaleTimeoutTripsCircuit(t *testing.T) {
	s, srv := newTestServer(t)
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	s.store.nowFunc = func() time.Time { return now }
	s.staleTimeout = 5 * time.Minute

	a, tok := newAgent(t, s, "stale-bot")
	sess := adminSession(s)

	code, _ := doJSON(t, "PUT", srv.URL+"/api/agents/"+a.ID+"/guard", map[string]int{
		"failure_threshold": 2,
		"cooldown_seconds":  60,
	}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("配置策略失败 %d", code)
	}

	// 派发 2 个任务并拉取（delivered），永不回写
	_ = createTask(t, srv, sess, a.ID)
	_ = createTask(t, srv, sess, a.ID)
	pulled := pullTasks(t, srv, tok)
	if len(pulled) != 2 {
		t.Fatalf("期望拉到 2 个任务，实际 %d", len(pulled))
	}

	// 推进时钟超过 staleTimeout → 自动触发熔断，不篡改 delivered 状态
	now = now.Add(6 * time.Minute)
	code, body := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "after timeout", "content": "blocked", "agent_ids": []string{a.ID},
	}, sess, "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("连续超时未回写应触发熔断 503，实际 %d: %s", code, body)
	}
	if !strings.Contains(string(body), "timed out") {
		t.Fatalf("错误详情应说明超时原因: %s", body)
	}

	// 确认历史 delivered 指派未被自动篡改
	var delivCount int
	if err := s.store.db.QueryRow(`SELECT COUNT(*) FROM task_assignments WHERE agent_id = ? AND status = 'delivered'`, a.ID).Scan(&delivCount); err != nil {
		t.Fatal(err)
	}
	if delivCount != 2 {
		t.Fatalf("delivered 指派不应被篡改，实际 %d", delivCount)
	}

	// 手动复位后历史超时不再重复跳闸
	code, _ = doJSON(t, "POST", srv.URL+"/api/agents/"+a.ID+"/guard/reset", map[string]any{}, sess, "")
	if code != http.StatusOK {
		t.Fatalf("复位失败 %d", code)
	}
	_ = createTask(t, srv, sess, a.ID)
}

func TestGuardLegacyDBUpgrade(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// 仅建旧版核心表（不含 agent_guards）
	_, err = rawDB.Exec(`
		CREATE TABLE agents (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, hostname TEXT NOT NULL DEFAULT '',
			os TEXT NOT NULL DEFAULT '', arch TEXT NOT NULL DEFAULT '', ip TEXT NOT NULL DEFAULT '',
			meta TEXT NOT NULL DEFAULT '{}', token_hash TEXT UNIQUE NOT NULL,
			created_at INTEGER NOT NULL, last_seen INTEGER NOT NULL
		);
		INSERT INTO agents (id, name, token_hash, created_at, last_seen)
		VALUES ('am_legacy01', 'legacy-bot', 'hash1', 1000, 1000);
	`)
	if err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	// 通过 openStore 自动平滑升级，不破坏存量数据
	st, err := openStore(dbPath)
	if err != nil {
		t.Fatalf("旧库平滑升级失败: %v", err)
	}
	defer st.Close()

	ag, err := st.agentByIDOrName("legacy-bot")
	if err != nil || ag.ID != "am_legacy01" {
		t.Fatalf("存量 Agent 应保持完整: ag=%v err=%v", ag, err)
	}
	if err := st.setAgentGuardPolicy(ag.ID, GuardPolicyUpdate{MaxTasksPerHour: intPtr(5)}); err != nil {
		t.Fatalf("升级后写入保护策略失败: %v", err)
	}
	gs, _, err := st.evaluateAgentGuard(ag.ID, ag.Name, 2000, 600)
	if err != nil || gs.MaxTasksPerHour != 5 || gs.State != CircuitClosed {
		t.Fatalf("升级后评估保护状态异常: gs=%v err=%v", gs, err)
	}
}
