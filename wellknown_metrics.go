package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strings"
)

// A2A Agent Card 结构（遵循 Agent2Agent 协议 /.well-known/agent.json 发现约定）。
// 仅暴露实例级非敏感元数据与在线 Agent 汇总计数，严禁泄露任何令牌、密钥、认证头、
// 私有提示词或单机主机名/IP。
type agentCardProvider struct {
	Organization string `json:"organization"`
	URL          string `json:"url"`
}

type agentCardCapabilities struct {
	Streaming              bool `json:"streaming"`
	PushNotifications      bool `json:"pushNotifications"`
	StateTransitionHistory bool `json:"stateTransitionHistory"`
}

type agentCardAuth struct {
	Schemes []string `json:"schemes"`
}

type agentCardSkill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

type agentCardStatus struct {
	AgentsTotal  int `json:"agents_total"`
	AgentsOnline int `json:"agents_online"`
}

type agentCard struct {
	Name               string                `json:"name"`
	Description        string                `json:"description"`
	URL                string                `json:"url"`
	Version            string                `json:"version"`
	ProtocolVersion    string                `json:"protocolVersion"`
	Provider           agentCardProvider     `json:"provider"`
	Capabilities       agentCardCapabilities `json:"capabilities"`
	DefaultInputModes  []string              `json:"defaultInputModes"`
	DefaultOutputModes []string              `json:"defaultOutputModes"`
	Authentication     agentCardAuth         `json:"authentication"`
	Skills             []agentCardSkill      `json:"skills"`
	Endpoints          map[string]string     `json:"endpoints"`
	Status             agentCardStatus       `json:"status"`
}

// agentCounts 只做纯数值聚合查询，不读取任何令牌、主机名、IP 或画像内容。
func (s *store) agentCounts(now, onlineTimeoutSec int64) (total, online int, err error) {
	err = s.db.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN ? - last_seen <= ? THEN 1 ELSE 0 END), 0)
		 FROM agents`, now, onlineTimeoutSec).Scan(&total, &online)
	return total, online, err
}

// taskStatusCounts 全量聚合任务状态分布（不读取标题、正文或结果，不受列表 200 条上限限制）。
func (s *store) taskStatusCounts() (map[string]int, error) {
	counts := map[string]int{
		"canceled": 0,
		"done":     0,
		"failed":   0,
		"partial":  0,
		"pending":  0,
		"running":  0,
	}
	rows, err := s.db.Query(
		`SELECT t.id, t.canceled_at, a.status
		 FROM tasks t LEFT JOIN task_assignments a ON a.task_id = t.id
		 ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var (
		curID       string
		curCanceled *int64
		curAssigns  []Assignment
		hasCur      bool
	)
	flush := func() {
		if !hasCur {
			return
		}
		st := aggregateStatus(&Task{CanceledAt: curCanceled}, curAssigns)
		counts[st]++
	}
	for rows.Next() {
		var tid string
		var canceledAt *int64
		var asStatus sql.NullString
		if err := rows.Scan(&tid, &canceledAt, &asStatus); err != nil {
			return nil, err
		}
		if hasCur && tid != curID {
			flush()
			curAssigns = curAssigns[:0]
		}
		if !hasCur || tid != curID {
			curID = tid
			curCanceled = canceledAt
			hasCur = true
		}
		if asStatus.Valid {
			curAssigns = append(curAssigns, Assignment{Status: asStatus.String})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	flush()
	return counts, nil
}

func (s *server) uptimeSeconds() float64 {
	if s.startedAt.IsZero() {
		return 0
	}
	d := s.now().Sub(s.startedAt).Seconds()
	if d < 0 {
		return 0
	}
	return d
}

// handleAgentCard 提供标准 A2A Agent Card（GET /.well-known/agent.json）。
func (s *server) handleAgentCard(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	total, online, err := s.store.agentCounts(s.now().Unix(), int64(s.cfg.OnlineTimeout.Seconds()))
	if err != nil {
		log.Printf("读取 A2A Agent Card 统计失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	card := agentCard{
		Name:            "Agent Matrix",
		Description:     "Lightweight Go + SQLite control plane for outbound agent registry, presence monitoring, guarded task dispatch, and OTLP cohort release review.",
		URL:             s.baseURL(),
		Version:         version,
		ProtocolVersion: "0.2.0",
		Provider: agentCardProvider{
			Organization: "Agent Matrix",
			URL:          "https://github.com/HankGuo/agent-matrix",
		},
		Capabilities: agentCardCapabilities{
			Streaming:              true,
			PushNotifications:      false,
			StateTransitionHistory: true,
		},
		DefaultInputModes:  []string{"text/plain", "application/json"},
		DefaultOutputModes: []string{"text/plain", "application/json"},
		Authentication: agentCardAuth{
			Schemes: []string{"cookie", "bearer"},
		},
		Skills: []agentCardSkill{
			{
				ID:          "agent-registry",
				Name:        "Agent Registry & Presence",
				Description: "Enroll outbound-only autonomous agents and track heartbeat liveness.",
				Tags:        []string{"registry", "heartbeat", "presence"},
			},
			{
				ID:          "task-dispatch",
				Name:        "Guarded Task Dispatch",
				Description: "Dispatch text and attachment tasks with per-agent rate limiting and failure circuit breaking.",
				Tags:        []string{"dispatch", "tasks", "rate-limit", "circuit-breaker"},
			},
			{
				ID:          "cohort-review",
				Name:        "OTLP Cohort Release Review",
				Description: "Compare paired OTLP traces and metadata-only task receipts for regression detection without prompt leakage.",
				Tags:        []string{"otel", "otlp", "evaluation", "receipts"},
			},
		},
		Endpoints: map[string]string{
			"health":      "/healthz",
			"metrics":     "/metrics",
			"setup":       "/setup.sh",
			"register":    "/api/register",
			"heartbeat":   "/api/heartbeat",
			"agent_tasks": "/api/agent/tasks",
			"tasks":       "/api/tasks",
			"agents":      "/api/agents",
		},
		Status: agentCardStatus{
			AgentsTotal:  total,
			AgentsOnline: online,
		},
	}
	writeJSON(w, http.StatusOK, card)
}

// handleMetrics 暴露对齐 OpenTelemetry GenAI 语义约定的 Prometheus 文本指标。
// 仅输出低基数聚合计数与运行态指标，不含任何密钥、令牌、Agent 名称、IP 或任务内容。
func (s *server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	now := s.now().Unix()
	total, online, err := s.store.agentCounts(now, int64(s.cfg.OnlineTimeout.Seconds()))
	if err != nil {
		log.Printf("采集 Agent 指标失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	taskCounts, err := s.store.taskStatusCounts()
	if err != nil {
		log.Printf("采集任务指标失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	openCircuits, err := s.store.countOpenCircuits(now, s.staleSec())
	if err != nil {
		log.Printf("采集熔断指标失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}

	var b strings.Builder
	b.Grow(1024)

	fmt.Fprintf(&b, "# HELP gen_ai_agent_matrix_agents_total Total number of registered agents managed by Agent Matrix.\n")
	fmt.Fprintf(&b, "# TYPE gen_ai_agent_matrix_agents_total gauge\n")
	fmt.Fprintf(&b, "gen_ai_agent_matrix_agents_total %d\n", total)

	fmt.Fprintf(&b, "# HELP gen_ai_agent_matrix_agents_online Number of registered agents currently online within the heartbeat timeout.\n")
	fmt.Fprintf(&b, "# TYPE gen_ai_agent_matrix_agents_online gauge\n")
	fmt.Fprintf(&b, "gen_ai_agent_matrix_agents_online %d\n", online)

	fmt.Fprintf(&b, "# HELP gen_ai_agent_matrix_tasks_total Current number of tasks grouped by aggregated status.\n")
	fmt.Fprintf(&b, "# TYPE gen_ai_agent_matrix_tasks_total gauge\n")
	for _, st := range []string{"canceled", "done", "failed", "partial", "pending", "running"} {
		fmt.Fprintf(&b, "gen_ai_agent_matrix_tasks_total{status=%q} %d\n", st, taskCounts[st])
	}

	fmt.Fprintf(&b, "# HELP gen_ai_agent_matrix_circuit_breakers_open Number of agents whose dispatch circuit breaker is currently open.\n")
	fmt.Fprintf(&b, "# TYPE gen_ai_agent_matrix_circuit_breakers_open gauge\n")
	fmt.Fprintf(&b, "gen_ai_agent_matrix_circuit_breakers_open %d\n", openCircuits)

	fmt.Fprintf(&b, "# HELP gen_ai_agent_matrix_dispatches_blocked_total Total task dispatches blocked by the control-plane guard.\n")
	fmt.Fprintf(&b, "# TYPE gen_ai_agent_matrix_dispatches_blocked_total counter\n")
	fmt.Fprintf(&b, "gen_ai_agent_matrix_dispatches_blocked_total{reason=%q} %d\n", BlockReasonCircuitOpen, s.blockedCircuitOpen.Load())
	fmt.Fprintf(&b, "gen_ai_agent_matrix_dispatches_blocked_total{reason=%q} %d\n", BlockReasonRateLimitDay, s.blockedRateDay.Load())
	fmt.Fprintf(&b, "gen_ai_agent_matrix_dispatches_blocked_total{reason=%q} %d\n", BlockReasonRateLimitHour, s.blockedRateHour.Load())

	fmt.Fprintf(&b, "# HELP gen_ai_agent_matrix_uptime_seconds Process uptime in seconds.\n")
	fmt.Fprintf(&b, "# TYPE gen_ai_agent_matrix_uptime_seconds gauge\n")
	fmt.Fprintf(&b, "gen_ai_agent_matrix_uptime_seconds %.3f\n", s.uptimeSeconds())

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}
