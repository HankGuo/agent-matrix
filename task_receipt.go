package main

import (
	"context"
	"database/sql"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"
)

// Explicit field allowlist: a receipt never reads task/agent content, names,
// hosts, credentials, results, or attachment data from the database.
type assignmentReceipt struct {
	ID               string `json:"assignment_id"`
	AgentID          string `json:"agent_id"`
	Round            int    `json:"round"`
	Status           string `json:"status"`
	DeliveryEvidence string `json:"delivery_evidence"`
	CreatedAt        int64  `json:"created_at"`
	PullRecordedAt   *int64 `json:"pull_recorded_at"`
	ResultReportedAt *int64 `json:"result_reported_at"`
}

type taskReceipt struct {
	Schema      string              `json:"schema"`
	CapturedAt  int64               `json:"captured_at"`
	TaskID      string              `json:"task_id"`
	Status      string              `json:"status"`
	CreatedAt   int64               `json:"created_at"`
	CanceledAt  *int64              `json:"canceled_at"`
	Assignments []assignmentReceipt `json:"assignments"`
}

func (s *store) taskReceipt(ctx context.Context, id string) (*taskReceipt, error) {
	// One statement yields a consistent snapshot even if a result or cancel
	// lands during export. LEFT JOIN preserves tasks without assignments.
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.created_at, t.canceled_at, a.id, a.agent_id, a.seq, a.status,
		       a.created_at, a.delivered_at, a.result_at
		FROM tasks t LEFT JOIN task_assignments a ON a.task_id = t.id
		WHERE t.id = ? ORDER BY a.seq, a.created_at, a.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := &taskReceipt{
		Schema: "agent-matrix.task-receipt.v1", CapturedAt: time.Now().Unix(),
		TaskID: id, Assignments: []assignmentReceipt{},
	}
	seen := false
	var states []Assignment
	for rows.Next() {
		seen = true
		var a assignmentReceipt
		var aid, agentID, status sql.NullString
		var round, created sql.NullInt64
		if err := rows.Scan(&out.CreatedAt, &out.CanceledAt, &aid, &agentID, &round, &status,
			&created, &a.PullRecordedAt, &a.ResultReportedAt); err != nil {
			return nil, err
		}
		if !aid.Valid {
			continue
		}
		a.ID, a.AgentID, a.Round, a.Status, a.CreatedAt = aid.String, agentID.String, int(round.Int64), status.String, created.Int64
		record := Assignment{Status: a.Status, DeliveredAt: a.PullRecordedAt, ResultAt: a.ResultReportedAt}
		a.DeliveryEvidence = deliveryEvidence(record)
		out.Assignments = append(out.Assignments, a)
		states = append(states, record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !seen {
		return nil, errTaskNotFound
	}
	out.Status = aggregateStatus(&Task{CanceledAt: out.CanceledAt}, states)
	if out.Status == "running" {
		out.Status = "awaiting_result" // A pull is not proof of receipt or execution.
	}
	return out, nil
}

func (s *server) handleTaskReceipt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if !strings.HasPrefix(id, "tsk_") {
		writeError(w, http.StatusBadRequest, "无效的任务 ID")
		return
	}
	out, err := s.store.taskReceipt(r.Context(), id)
	switch {
	case errors.Is(err, errTaskNotFound):
		writeError(w, http.StatusNotFound, "任务不存在")
	case err != nil:
		writeError(w, http.StatusInternalServerError, "内部错误")
	default:
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{
			"filename": id + "-receipt.json",
		}))
		writeJSON(w, http.StatusOK, out)
	}
}
