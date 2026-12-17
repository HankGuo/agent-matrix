package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"
)

// 控制面派发限流与失败熔断状态常量。
const (
	CircuitClosed   = "closed"
	CircuitOpen     = "open"
	CircuitHalfOpen = "half_open"

	BlockReasonCircuitOpen   = "circuit_open"
	BlockReasonRateLimitHour = "rate_limit_hour"
	BlockReasonRateLimitDay  = "rate_limit_day"

	globalGuardKey = ""
	guardLimitMax  = 1_000_000
)

// GuardPolicy 描述可配置的派发保护策略；各项 0 表示不限制或禁用。
type GuardPolicy struct {
	MaxTasksPerHour  int `json:"max_tasks_per_hour"`
	MaxTasksPerDay   int `json:"max_tasks_per_day"`
	FailureThreshold int `json:"failure_threshold"`
	CooldownSeconds  int `json:"cooldown_seconds"`
}

// GuardPolicyUpdate 用于 PUT 策略更新请求：nil 表示继承全局默认（全局接口按 0 处理）。
type GuardPolicyUpdate struct {
	MaxTasksPerHour  *int `json:"max_tasks_per_hour"`
	MaxTasksPerDay   *int `json:"max_tasks_per_day"`
	FailureThreshold *int `json:"failure_threshold"`
	CooldownSeconds  *int `json:"cooldown_seconds"`
}

// GuardStatus 是单个 Agent 的生效策略与实时熔断/配额视图。
type GuardStatus struct {
	AgentID                  string `json:"agent_id,omitempty"`
	AgentName                string `json:"agent_name,omitempty"`
	MaxTasksPerHour          int    `json:"max_tasks_per_hour"`
	MaxTasksPerDay           int    `json:"max_tasks_per_day"`
	FailureThreshold         int    `json:"failure_threshold"`
	CooldownSeconds          int    `json:"cooldown_seconds"`
	State                    string `json:"state"`
	ConsecutiveFailures      int    `json:"consecutive_failures"`
	TasksLastHour            int    `json:"tasks_last_hour"`
	TasksLastDay             int    `json:"tasks_last_day"`
	OpenedAt                 *int64 `json:"opened_at,omitempty"`
	CooldownRemainingSeconds int64  `json:"cooldown_remaining_seconds"`
	LastFailureAt            *int64 `json:"last_failure_at,omitempty"`
	LastFailureReason        string `json:"last_failure_reason,omitempty"`
	UpdatedAt                int64  `json:"updated_at,omitempty"`
}

// dispatchBlockError 在任务派发被熔断器或配额拒绝时返回结构化响应。
type dispatchBlockError struct {
	HTTPStatus        int          `json:"-"`
	Message           string       `json:"error"`
	Code              string       `json:"code"`
	Reason            string       `json:"reason"`
	AgentID           string       `json:"agent_id"`
	AgentName         string       `json:"agent_name"`
	Detail            string       `json:"detail"`
	Limit             int          `json:"limit,omitempty"`
	Used              int          `json:"used,omitempty"`
	Window            string       `json:"window,omitempty"`
	RetryAfterSeconds int64        `json:"retry_after_seconds,omitempty"`
	ResetEndpoint     string       `json:"reset_endpoint"`
	Guard             *GuardStatus `json:"guard,omitempty"`
}

type guardRow struct {
	maxHour             sql.NullInt64
	maxDay              sql.NullInt64
	failureThreshold    sql.NullInt64
	cooldownSeconds     sql.NullInt64
	consecutiveFailures int
	circuitState        string
	openedAt            sql.NullInt64
	lastFailureAt       sql.NullInt64
	lastFailureReason   string
	resetAt             int64
	updatedAt           int64
}

func validateGuardUpdate(u GuardPolicyUpdate) error {
	check := func(name string, p *int) error {
		if p == nil {
			return nil
		}
		if *p < 0 || *p > guardLimitMax {
			return fmt.Errorf("%s 必须在 0-%d 之间", name, guardLimitMax)
		}
		return nil
	}
	if err := check("max_tasks_per_hour", u.MaxTasksPerHour); err != nil {
		return err
	}
	if err := check("max_tasks_per_day", u.MaxTasksPerDay); err != nil {
		return err
	}
	if err := check("failure_threshold", u.FailureThreshold); err != nil {
		return err
	}
	if err := check("cooldown_seconds", u.CooldownSeconds); err != nil {
		return err
	}
	return nil
}

func toNullInt64(p *int) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*p), Valid: true}
}

func effectiveInt(override sql.NullInt64, def int) int {
	if override.Valid {
		return int(override.Int64)
	}
	return def
}

// ---- 存储层 ----

func (s *store) getGuardRow(agentID string) (guardRow, error) {
	var r guardRow
	err := s.db.QueryRow(
		`SELECT max_tasks_per_hour, max_tasks_per_day, failure_threshold, cooldown_seconds,
		        consecutive_failures, circuit_state, opened_at, last_failure_at,
		        last_failure_reason, reset_at, updated_at
		 FROM agent_guards WHERE agent_id = ?`, agentID).
		Scan(&r.maxHour, &r.maxDay, &r.failureThreshold, &r.cooldownSeconds,
			&r.consecutiveFailures, &r.circuitState, &r.openedAt, &r.lastFailureAt,
			&r.lastFailureReason, &r.resetAt, &r.updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return guardRow{circuitState: CircuitClosed}, nil
	}
	if err != nil {
		return guardRow{}, err
	}
	if r.circuitState == "" {
		r.circuitState = CircuitClosed
	}
	return r, nil
}

func (s *store) getDefaultGuardPolicy() (GuardPolicy, error) {
	r, err := s.getGuardRow(globalGuardKey)
	if err != nil {
		return GuardPolicy{}, err
	}
	return GuardPolicy{
		MaxTasksPerHour:  effectiveInt(r.maxHour, 0),
		MaxTasksPerDay:   effectiveInt(r.maxDay, 0),
		FailureThreshold: effectiveInt(r.failureThreshold, 0),
		CooldownSeconds:  effectiveInt(r.cooldownSeconds, 0),
	}, nil
}

func (s *store) setDefaultGuardPolicy(u GuardPolicyUpdate) (GuardPolicy, error) {
	p := GuardPolicy{}
	if u.MaxTasksPerHour != nil {
		p.MaxTasksPerHour = *u.MaxTasksPerHour
	}
	if u.MaxTasksPerDay != nil {
		p.MaxTasksPerDay = *u.MaxTasksPerDay
	}
	if u.FailureThreshold != nil {
		p.FailureThreshold = *u.FailureThreshold
	}
	if u.CooldownSeconds != nil {
		p.CooldownSeconds = *u.CooldownSeconds
	}
	now := s.now()
	_, err := s.db.Exec(
		`INSERT INTO agent_guards (agent_id, max_tasks_per_hour, max_tasks_per_day, failure_threshold, cooldown_seconds, updated_at)
		 VALUES ('', ?, ?, ?, ?, ?)
		 ON CONFLICT(agent_id) DO UPDATE SET
		   max_tasks_per_hour = excluded.max_tasks_per_hour,
		   max_tasks_per_day  = excluded.max_tasks_per_day,
		   failure_threshold  = excluded.failure_threshold,
		   cooldown_seconds   = excluded.cooldown_seconds,
		   updated_at         = excluded.updated_at`,
		p.MaxTasksPerHour, p.MaxTasksPerDay, p.FailureThreshold, p.CooldownSeconds, now)
	return p, err
}

func (s *store) setAgentGuardPolicy(agentID string, u GuardPolicyUpdate) error {
	now := s.now()
	_, err := s.db.Exec(
		`INSERT INTO agent_guards (agent_id, max_tasks_per_hour, max_tasks_per_day, failure_threshold, cooldown_seconds, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(agent_id) DO UPDATE SET
		   max_tasks_per_hour = excluded.max_tasks_per_hour,
		   max_tasks_per_day  = excluded.max_tasks_per_day,
		   failure_threshold  = excluded.failure_threshold,
		   cooldown_seconds   = excluded.cooldown_seconds,
		   updated_at         = excluded.updated_at`,
		agentID,
		toNullInt64(u.MaxTasksPerHour),
		toNullInt64(u.MaxTasksPerDay),
		toNullInt64(u.FailureThreshold),
		toNullInt64(u.CooldownSeconds),
		now,
	)
	return err
}

func (s *store) resetAgentGuard(agentID string) error {
	now := s.now()
	_, err := s.db.Exec(
		`INSERT INTO agent_guards (agent_id, consecutive_failures, circuit_state, opened_at, last_failure_reason, reset_at, updated_at)
		 VALUES (?, 0, 'closed', NULL, '', ?, ?)
		 ON CONFLICT(agent_id) DO UPDATE SET
		   consecutive_failures = 0,
		   circuit_state        = 'closed',
		   opened_at            = NULL,
		   last_failure_reason  = '',
		   reset_at             = excluded.reset_at,
		   updated_at           = excluded.updated_at`,
		agentID, now, now)
	return err
}

func (s *store) markGuardHalfOpen(agentID string, now int64) error {
	_, err := s.db.Exec(
		`UPDATE agent_guards SET circuit_state = 'half_open', updated_at = ? WHERE agent_id = ?`,
		now, agentID)
	return err
}

func (s *store) tripGuardOpen(agentID string, now int64, reason string) error {
	_, err := s.db.Exec(
		`INSERT INTO agent_guards (agent_id, circuit_state, opened_at, last_failure_at, last_failure_reason, updated_at)
		 VALUES (?, 'open', ?, ?, ?, ?)
		 ON CONFLICT(agent_id) DO UPDATE SET
		   circuit_state       = 'open',
		   opened_at           = excluded.opened_at,
		   last_failure_at     = excluded.last_failure_at,
		   last_failure_reason = excluded.last_failure_reason,
		   updated_at          = excluded.updated_at`,
		agentID, now, now, reason, now)
	return err
}

func (s *store) countDispatchesSince(agentID string, since int64) (int, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM task_assignments
		 WHERE agent_id = ? AND created_at >= ? AND status != 'canceled'`,
		agentID, since).Scan(&n)
	return n, err
}

func (s *store) countStaleDelivered(agentID string, staleCutoff, resetAt int64) (int, error) {
	var n int
	err := s.db.QueryRow(
		`SELECT COUNT(*) FROM task_assignments
		 WHERE agent_id = ? AND status = 'delivered'
		   AND delivered_at IS NOT NULL AND delivered_at <= ? AND delivered_at > ?`,
		agentID, staleCutoff, resetAt).Scan(&n)
	return n, err
}

// evaluateAgentGuard 计算 Agent 的生效保护策略、滑动窗口用量与熔断器状态。
// 当超时未回写或已达阈值时自动触发熔断；冷却期满后进入 half_open 试探态。
func (s *store) evaluateAgentGuard(agentID, agentName string, now, staleSec int64) (*GuardStatus, bool, error) {
	def, err := s.getDefaultGuardPolicy()
	if err != nil {
		return nil, false, err
	}
	row, err := s.getGuardRow(agentID)
	if err != nil {
		return nil, false, err
	}

	eff := GuardPolicy{
		MaxTasksPerHour:  effectiveInt(row.maxHour, def.MaxTasksPerHour),
		MaxTasksPerDay:   effectiveInt(row.maxDay, def.MaxTasksPerDay),
		FailureThreshold: effectiveInt(row.failureThreshold, def.FailureThreshold),
		CooldownSeconds:  effectiveInt(row.cooldownSeconds, def.CooldownSeconds),
	}

	hourUsed, err := s.countDispatchesSince(agentID, now-3600)
	if err != nil {
		return nil, false, err
	}
	dayUsed, err := s.countDispatchesSince(agentID, now-86400)
	if err != nil {
		return nil, false, err
	}
	staleCount, err := s.countStaleDelivered(agentID, now-staleSec, row.resetAt)
	if err != nil {
		return nil, false, err
	}

	totalFailures := row.consecutiveFailures + staleCount
	state := row.circuitState
	var openedAt *int64
	if row.openedAt.Valid {
		v := row.openedAt.Int64
		openedAt = &v
	}
	var lastFailAt *int64
	if row.lastFailureAt.Valid {
		v := row.lastFailureAt.Int64
		lastFailAt = &v
	}
	lastReason := row.lastFailureReason
	updatedAt := row.updatedAt

	// 关闭态下达到连续失败（含超时未回写）阈值：自动跳闸为 open
	if state == CircuitClosed && eff.FailureThreshold > 0 && totalFailures >= eff.FailureThreshold {
		reason := lastReason
		if staleCount > 0 {
			reason = "assignment timed out without result"
		} else if reason == "" {
			reason = "consecutive failure threshold reached"
		}
		if err := s.tripGuardOpen(agentID, now, reason); err != nil {
			return nil, false, err
		}
		state = CircuitOpen
		v := now
		openedAt = &v
		lastFailAt = &v
		lastReason = reason
		updatedAt = now
	}

	// 半开态试探任务本身超时：立即重新跳闸
	if state == CircuitHalfOpen && openedAt != nil {
		probeSince := *openedAt + int64(eff.CooldownSeconds)
		var timedOutProbe int
		if err := s.db.QueryRow(
			`SELECT COUNT(*) FROM task_assignments
			 WHERE agent_id = ? AND status = 'delivered'
			   AND delivered_at IS NOT NULL AND created_at >= ? AND delivered_at <= ?`,
			agentID, probeSince, now-staleSec).Scan(&timedOutProbe); err != nil {
			return nil, false, err
		}
		if timedOutProbe > 0 {
			reason := "half-open probe assignment timed out"
			if err := s.tripGuardOpen(agentID, now, reason); err != nil {
				return nil, false, err
			}
			state = CircuitOpen
			v := now
			openedAt = &v
			lastFailAt = &v
			lastReason = reason
			updatedAt = now
		}
	}

	var cooldownRemaining int64
	hasInFlightProbe := false
	if state == CircuitOpen && openedAt != nil && eff.CooldownSeconds > 0 {
		elapsed := now - *openedAt
		if elapsed >= int64(eff.CooldownSeconds) {
			state = CircuitHalfOpen
		} else {
			cooldownRemaining = int64(eff.CooldownSeconds) - elapsed
		}
	}
	if state == CircuitHalfOpen && openedAt != nil {
		probeSince := *openedAt + int64(eff.CooldownSeconds)
		var inFlight int
		if err := s.db.QueryRow(
			`SELECT COUNT(*) FROM task_assignments
			 WHERE agent_id = ? AND status IN ('pending','delivered') AND created_at >= ?`,
			agentID, probeSince).Scan(&inFlight); err != nil {
			return nil, false, err
		}
		hasInFlightProbe = inFlight > 0
	}

	return &GuardStatus{
		AgentID:                  agentID,
		AgentName:                agentName,
		MaxTasksPerHour:          eff.MaxTasksPerHour,
		MaxTasksPerDay:           eff.MaxTasksPerDay,
		FailureThreshold:         eff.FailureThreshold,
		CooldownSeconds:          eff.CooldownSeconds,
		State:                    state,
		ConsecutiveFailures:      totalFailures,
		TasksLastHour:            hourUsed,
		TasksLastDay:             dayUsed,
		OpenedAt:                 openedAt,
		CooldownRemainingSeconds: cooldownRemaining,
		LastFailureAt:            lastFailAt,
		LastFailureReason:        lastReason,
		UpdatedAt:                updatedAt,
	}, hasInFlightProbe, nil
}

// recordAgentTaskOutcome 在 Agent 回写任务结果后更新连续失败计数与熔断状态。
// 成功（done）清零连续失败并关闭熔断器；失败（failed）累加并在达到阈值或半开试探失败时跳闸。
func (s *store) recordAgentTaskOutcome(agentID string, success bool, detail string, staleSec int64) error {
	now := s.now()
	if success {
		_, err := s.db.Exec(
			`INSERT INTO agent_guards (agent_id, consecutive_failures, circuit_state, opened_at, last_failure_reason, reset_at, updated_at)
			 VALUES (?, 0, 'closed', NULL, '', ?, ?)
			 ON CONFLICT(agent_id) DO UPDATE SET
			   consecutive_failures = 0,
			   circuit_state        = 'closed',
			   opened_at            = NULL,
			   last_failure_reason  = '',
			   reset_at             = excluded.reset_at,
			   updated_at           = excluded.updated_at`,
			agentID, now, now)
		return err
	}

	def, err := s.getDefaultGuardPolicy()
	if err != nil {
		return err
	}
	row, err := s.getGuardRow(agentID)
	if err != nil {
		return err
	}
	threshold := effectiveInt(row.failureThreshold, def.FailureThreshold)
	staleCount, err := s.countStaleDelivered(agentID, now-staleSec, row.resetAt)
	if err != nil {
		return err
	}
	newFailures := row.consecutiveFailures + 1
	totalFailures := newFailures + staleCount

	reason := clean(detail, 200)
	if reason == "" {
		reason = "task failed"
	}
	nextState := row.circuitState
	nextOpened := row.openedAt
	if nextState == CircuitHalfOpen || (threshold > 0 && totalFailures >= threshold) {
		nextState = CircuitOpen
		nextOpened = sql.NullInt64{Int64: now, Valid: true}
	}

	_, err = s.db.Exec(
		`INSERT INTO agent_guards (agent_id, consecutive_failures, circuit_state, opened_at, last_failure_at, last_failure_reason, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(agent_id) DO UPDATE SET
		   consecutive_failures = excluded.consecutive_failures,
		   circuit_state        = excluded.circuit_state,
		   opened_at            = excluded.opened_at,
		   last_failure_at      = excluded.last_failure_at,
		   last_failure_reason  = excluded.last_failure_reason,
		   updated_at           = excluded.updated_at`,
		agentID, newFailures, nextState, nextOpened, now, reason, now)
	return err
}

// countOpenCircuits 统计当前处于 open 熔断态的已注册 Agent 数（供 /metrics 使用）。
func (s *store) countOpenCircuits(now, staleSec int64) (int, error) {
	agents, err := s.listAgents()
	if err != nil {
		return 0, err
	}
	open := 0
	for _, a := range agents {
		st, _, err := s.evaluateAgentGuard(a.ID, a.Name, now, staleSec)
		if err != nil {
			return 0, err
		}
		if st.State == CircuitOpen {
			open++
		}
	}
	return open, nil
}

// ---- 服务层执行与管理接口 ----

func (s *server) now() time.Time {
	return s.store.nowTime()
}

func (s *server) staleSec() int64 {
	if s.staleTimeout > 0 {
		return int64(s.staleTimeout.Seconds())
	}
	return int64(staleAfter.Seconds())
}

func (s *server) recordBlockedDispatch(reason string) {
	switch reason {
	case BlockReasonCircuitOpen:
		s.blockedCircuitOpen.Add(1)
	case BlockReasonRateLimitHour:
		s.blockedRateHour.Add(1)
	case BlockReasonRateLimitDay:
		s.blockedRateDay.Add(1)
	}
}

// checkAndPrepareDispatch 对目标 Agent 列表做原子前置校验：
// 任一 Agent 熔断打开或配额耗尽即整批拒绝；全部通过时将冷却到期的 Agent 置入 half_open。
func (s *server) checkAndPrepareDispatch(agentIDs []string) (*dispatchBlockError, error) {
	now := s.now().Unix()
	staleSec := s.staleSec()
	toHalfOpen := make([]string, 0)

	for _, aid := range agentIDs {
		ag, err := s.store.agentByID(aid)
		if err != nil {
			return nil, err
		}
		st, hasInFlightProbe, err := s.store.evaluateAgentGuard(ag.ID, ag.Name, now, staleSec)
		if err != nil {
			return nil, err
		}

		if st.State == CircuitOpen {
			s.recordBlockedDispatch(BlockReasonCircuitOpen)
			detail := fmt.Sprintf("consecutive failures (%d) reached threshold (%d)", st.ConsecutiveFailures, st.FailureThreshold)
			if st.LastFailureReason != "" {
				detail += ": " + st.LastFailureReason
			}
			return &dispatchBlockError{
				HTTPStatus:        http.StatusServiceUnavailable,
				Message:           fmt.Sprintf("Agent %s 熔断器已打开，暂停派发（POST /api/agents/%s/guard/reset 可手动复位）", ag.Name, ag.ID),
				Code:              BlockReasonCircuitOpen,
				Reason:            BlockReasonCircuitOpen,
				AgentID:           ag.ID,
				AgentName:         ag.Name,
				Detail:            detail,
				RetryAfterSeconds: st.CooldownRemainingSeconds,
				ResetEndpoint:     fmt.Sprintf("/api/agents/%s/guard/reset", ag.ID),
				Guard:             st,
			}, nil
		}

		if st.State == CircuitHalfOpen && hasInFlightProbe {
			s.recordBlockedDispatch(BlockReasonCircuitOpen)
			return &dispatchBlockError{
				HTTPStatus:    http.StatusServiceUnavailable,
				Message:       fmt.Sprintf("Agent %s 处于半开试探态，已有试探任务执行中，请等待结果或手动复位", ag.Name),
				Code:          BlockReasonCircuitOpen,
				Reason:        BlockReasonCircuitOpen,
				AgentID:       ag.ID,
				AgentName:     ag.Name,
				Detail:        "circuit breaker is half-open with an in-flight probe assignment",
				ResetEndpoint: fmt.Sprintf("/api/agents/%s/guard/reset", ag.ID),
				Guard:         st,
			}, nil
		}

		if st.MaxTasksPerHour > 0 && st.TasksLastHour >= st.MaxTasksPerHour {
			s.recordBlockedDispatch(BlockReasonRateLimitHour)
			return &dispatchBlockError{
				HTTPStatus:    http.StatusTooManyRequests,
				Message:       fmt.Sprintf("Agent %s 已达每小时派发上限（%d/%d），请稍后重试或调整策略", ag.Name, st.TasksLastHour, st.MaxTasksPerHour),
				Code:          BlockReasonRateLimitHour,
				Reason:        BlockReasonRateLimitHour,
				AgentID:       ag.ID,
				AgentName:     ag.Name,
				Detail:        fmt.Sprintf("hourly task quota exceeded (%d/%d in last 1h)", st.TasksLastHour, st.MaxTasksPerHour),
				Limit:         st.MaxTasksPerHour,
				Used:          st.TasksLastHour,
				Window:        "1h",
				ResetEndpoint: fmt.Sprintf("/api/agents/%s/guard", ag.ID),
				Guard:         st,
			}, nil
		}

		if st.MaxTasksPerDay > 0 && st.TasksLastDay >= st.MaxTasksPerDay {
			s.recordBlockedDispatch(BlockReasonRateLimitDay)
			return &dispatchBlockError{
				HTTPStatus:    http.StatusTooManyRequests,
				Message:       fmt.Sprintf("Agent %s 已达每日派发上限（%d/%d），请稍后重试或调整策略", ag.Name, st.TasksLastDay, st.MaxTasksPerDay),
				Code:          BlockReasonRateLimitDay,
				Reason:        BlockReasonRateLimitDay,
				AgentID:       ag.ID,
				AgentName:     ag.Name,
				Detail:        fmt.Sprintf("daily task quota exceeded (%d/%d in last 24h)", st.TasksLastDay, st.MaxTasksPerDay),
				Limit:         st.MaxTasksPerDay,
				Used:          st.TasksLastDay,
				Window:        "24h",
				ResetEndpoint: fmt.Sprintf("/api/agents/%s/guard", ag.ID),
				Guard:         st,
			}, nil
		}

		if st.State == CircuitHalfOpen {
			toHalfOpen = append(toHalfOpen, ag.ID)
		}
	}

	for _, aid := range toHalfOpen {
		if err := s.store.markGuardHalfOpen(aid, now); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func writeDispatchBlocked(w http.ResponseWriter, block *dispatchBlockError) {
	if block.RetryAfterSeconds > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(block.RetryAfterSeconds, 10))
	}
	writeJSON(w, block.HTTPStatus, block)
}

func (s *server) handleGetDefaultGuard(w http.ResponseWriter, _ *http.Request) {
	p, err := s.store.getDefaultGuardPolicy()
	if err != nil {
		log.Printf("读取全局保护策略失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *server) handleUpdateDefaultGuard(w http.ResponseWriter, r *http.Request) {
	var req GuardPolicyUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validateGuardUpdate(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, err := s.store.setDefaultGuardPolicy(req)
	if err != nil {
		log.Printf("更新全局保护策略失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	log.Printf("全局派发保护策略已更新: hour=%d day=%d fail=%d cooldown=%ds",
		p.MaxTasksPerHour, p.MaxTasksPerDay, p.FailureThreshold, p.CooldownSeconds)
	s.publish("agents")
	writeJSON(w, http.StatusOK, p)
}

func (s *server) handleGetAgentGuard(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("id")
	if key == "_default" {
		s.handleGetDefaultGuard(w, r)
		return
	}
	ag, err := s.store.agentByIDOrName(key)
	if errors.Is(err, errAgentNotFound) {
		writeError(w, http.StatusNotFound, "Agent 不存在")
		return
	}
	if err != nil {
		log.Printf("查询 Agent 失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	st, _, err := s.store.evaluateAgentGuard(ag.ID, ag.Name, s.now().Unix(), s.staleSec())
	if err != nil {
		log.Printf("查询 Agent 保护状态失败 (%s): %v", ag.ID, err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleUpdateAgentGuard(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("id")
	if key == "_default" {
		s.handleUpdateDefaultGuard(w, r)
		return
	}
	ag, err := s.store.agentByIDOrName(key)
	if errors.Is(err, errAgentNotFound) {
		writeError(w, http.StatusNotFound, "Agent 不存在")
		return
	}
	if err != nil {
		log.Printf("查询 Agent 失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	var req GuardPolicyUpdate
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validateGuardUpdate(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.store.setAgentGuardPolicy(ag.ID, req); err != nil {
		log.Printf("更新 Agent 保护策略失败 (%s): %v", ag.ID, err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	st, _, err := s.store.evaluateAgentGuard(ag.ID, ag.Name, s.now().Unix(), s.staleSec())
	if err != nil {
		log.Printf("读取 Agent 保护状态失败 (%s): %v", ag.ID, err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	log.Printf("Agent %s (%s) 保护策略已更新: hour=%d day=%d fail=%d cooldown=%ds",
		ag.Name, ag.ID, st.MaxTasksPerHour, st.MaxTasksPerDay, st.FailureThreshold, st.CooldownSeconds)
	s.publish("agents")
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleResetAgentGuard(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("id")
	ag, err := s.store.agentByIDOrName(key)
	if errors.Is(err, errAgentNotFound) {
		writeError(w, http.StatusNotFound, "Agent 不存在")
		return
	}
	if err != nil {
		log.Printf("查询 Agent 失败: %v", err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	if err := s.store.resetAgentGuard(ag.ID); err != nil {
		log.Printf("复位 Agent 熔断器失败 (%s): %v", ag.ID, err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	st, _, err := s.store.evaluateAgentGuard(ag.ID, ag.Name, s.now().Unix(), s.staleSec())
	if err != nil {
		log.Printf("读取 Agent 保护状态失败 (%s): %v", ag.ID, err)
		writeError(w, http.StatusInternalServerError, "内部错误")
		return
	}
	log.Printf("Agent %s (%s) 熔断器已手动复位", ag.Name, ag.ID)
	s.publish("agents")
	writeJSON(w, http.StatusOK, st)
}
