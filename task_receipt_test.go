package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTaskReceiptHTTP(t *testing.T) {
	s, srv := newTestServer(t)
	session := adminSession(s)
	a, token := newAgent(t, s, "PRIVATE-AGENT-NAME")
	code, raw := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "PRIVATE-TITLE", "content": "PRIVATE-MESSAGE", "agent_ids": []string{a.ID},
	}, session, "")
	if code != 200 && code != 201 {
		t.Fatalf("create: %d %s", code, raw)
	}
	id := mustJSON(t, raw)["task"].(map[string]any)["id"].(string)
	base := srv.URL + "/api/tasks"
	path := base + "/" + id + "/receipt"
	for _, bearer := range []string{"", token} {
		if code, _ := doJSON(t, "GET", path, nil, "", bearer); code != http.StatusUnauthorized {
			t.Fatalf("receipt without admin session: %d", code)
		}
	}
	for p, want := range map[string]int{"/tsk_notfound/receipt": 404, "/invalid/receipt": 400} {
		if code, _ := doJSON(t, "GET", base+p, nil, session, ""); code != want {
			t.Fatalf("receipt %s: got %d want %d", p, code, want)
		}
	}
	load := func() taskReceipt {
		t.Helper()
		req, err := http.NewRequest("GET", path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" ||
			!strings.Contains(res.Header.Get("Content-Disposition"), id+"-receipt.json") {
			t.Fatalf("receipt response: %s %v", res.Status, res.Header)
		}
		if strings.Contains(string(body), "PRIVATE-") || strings.Contains(string(body), token) {
			t.Fatalf("private content in receipt: %s", body)
		}
		var receipt taskReceipt
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.TaskID != id || receipt.Schema != "agent-matrix.task-receipt.v1" ||
			receipt.CreatedAt <= 0 || receipt.CapturedAt < receipt.CreatedAt || len(receipt.Assignments) != 1 {
			t.Fatalf("bad receipt: %+v", receipt)
		}
		return receipt
	}
	pending := load()
	if a := pending.Assignments[0]; pending.Status != "pending" || a.Status != AsPending ||
		a.DeliveryEvidence != "awaiting_pull" || a.PullRecordedAt != nil || a.ResultReportedAt != nil || a.Round != 1 {
		t.Fatalf("pending evidence: %+v", pending)
	}
	// Do not start an executor: pull and callback are inert HTTP fixtures.
	if code, _ := doJSON(t, "GET", srv.URL+"/api/agent/tasks", nil, "", token); code != 200 {
		t.Fatalf("pull: %d", code)
	}
	pulled := load()
	if a := pulled.Assignments[0]; pulled.Status != "awaiting_result" || a.Status != AsDelivered ||
		a.DeliveryEvidence != "delivery_unconfirmed" || a.PullRecordedAt == nil || a.ResultReportedAt != nil {
		t.Fatalf("pull evidence: %+v", pulled)
	}
	assignment := pulled.Assignments[0].ID
	code, _ = doJSON(t, "POST", srv.URL+"/api/agent/tasks/"+assignment+"/result",
		map[string]string{"status": "done", "result": "PRIVATE-RESULT"}, "", token)
	if code != 200 {
		t.Fatalf("report: %d", code)
	}
	done := load()
	if a := done.Assignments[0]; done.Status != "done" || a.Status != AsDone || a.AgentID != pending.Assignments[0].AgentID ||
		a.DeliveryEvidence != "result_reported" || a.PullRecordedAt == nil || a.ResultReportedAt == nil {
		t.Fatalf("report evidence: %+v", done)
	}
}

func TestTaskReceiptEmptyAndCanceled(t *testing.T) {
	s, _ := newTestServer(t)
	task, err := s.store.createTask("title", "body", nil)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.store.taskReceipt(t.Context(), task.ID)
	if err != nil || before.Status != "pending" || before.Assignments == nil || len(before.Assignments) != 0 {
		t.Fatalf("empty task: %+v, %v", before, err)
	}
	worker, _ := newAgent(t, s, "cancel-fixture")
	task, err = s.store.createTask("title", "body", []string{worker.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.cancelTask(task.ID); err != nil {
		t.Fatal(err)
	}
	after, err := s.store.taskReceipt(t.Context(), task.ID)
	if err != nil || after.Status != "canceled" || after.CanceledAt == nil || len(after.Assignments) != 1 ||
		after.Assignments[0].Status != AsCanceled || after.Assignments[0].DeliveryEvidence != "unknown" {
		t.Fatalf("canceled task: %+v, %v", after, err)
	}
}
