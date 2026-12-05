package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- 测试用的 ResponseWriter ----

// sseWriter 是并发安全的 http.ResponseWriter + http.Flusher。
// SSE 处理器在后台协程里写、测试在主协程里读，httptest.ResponseRecorder
// 不满足并发安全（bytes.Buffer），故自建一个带锁的版本。
type sseWriter struct {
	mu     sync.Mutex
	header http.Header
	code   int
	body   bytes.Buffer
	flush  int
}

func newSSEWriter() *sseWriter {
	return &sseWriter{header: make(http.Header)}
}

func (w *sseWriter) Header() http.Header { return w.header }

func (w *sseWriter) WriteHeader(code int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.code == 0 {
		w.code = code
	}
}

func (w *sseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.body.Write(p)
}

func (w *sseWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flush++
}

// bodySnapshot 返回已写入的响应体快照（与后台写协程互斥安全）。
func (w *sseWriter) bodySnapshot() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

// flushCount 返回已 flush 的次数。
func (w *sseWriter) flushCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.flush
}

// snapshot 返回状态码与响应头副本，仅允许在处理器退出后调用。
func (w *sseWriter) snapshot() (int, http.Header) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.code, w.header.Clone()
}

// plainWriter 只实现 http.ResponseWriter，不实现 http.Flusher。
type plainWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *plainWriter) Header() http.Header { return w.header }

func (w *plainWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}

func (w *plainWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.body.Write(p)
}

// ---- broker 观测辅助 ----

// brokerSubscribers 返回当前订阅者数量。
func brokerSubscribers(b *sseBroker) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

// waitForSubscribers 轮询等待订阅者数量达到期望值，超时即失败。
func waitForSubscribers(t *testing.T, b *sseBroker, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		got := brokerSubscribers(b)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待订阅者数量 = %d 超时，实际 %d", want, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// readSSEFrame 读一个 SSE 帧（以空行结尾），带超时防止用例挂死。
func readSSEFrame(t *testing.T, br *bufio.Reader, timeout time.Duration) string {
	t.Helper()
	type result struct {
		frame string
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		var sb strings.Builder
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				ch <- result{err: err}
				return
			}
			sb.WriteString(line)
			if line == "\n" {
				break
			}
		}
		ch <- result{frame: sb.String()}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("读取 SSE 帧失败: %v", r.err)
		}
		return r.frame
	case <-time.After(timeout):
		t.Fatalf("读取 SSE 帧超时（%s）", timeout)
		return ""
	}
}

// ---- broker 单测 ----

// TestSSEBrokerPublishFanOut 验证发布把 topic 投递给每一个订阅者。
func TestSSEBrokerPublishFanOut(t *testing.T) {
	b := newSSEBroker()
	a := b.subscribe()
	c := b.subscribe()
	if cap(a) != 16 {
		t.Fatalf("订阅缓冲容量 = %d，期望 16", cap(a))
	}
	if n := brokerSubscribers(b); n != 2 {
		t.Fatalf("订阅者数量 = %d，期望 2", n)
	}
	b.publish("agents")
	for i, ch := range []chan string{a, c} {
		select {
		case got := <-ch:
			if got != "agents" {
				t.Fatalf("订阅者 %d 收到 %q，期望 agents", i, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("订阅者 %d 未收到事件", i)
		}
	}
}

// TestSSEBrokerUnsubscribeStopsDelivery 验证退订后不再收到事件。
func TestSSEBrokerUnsubscribeStopsDelivery(t *testing.T) {
	b := newSSEBroker()
	ch := b.subscribe()
	b.publish("first")
	select {
	case got := <-ch:
		if got != "first" {
			t.Fatalf("退订前收到 %q，期望 first", got)
		}
	case <-time.After(time.Second):
		t.Fatal("退订前未收到事件")
	}

	b.unsubscribe(ch)
	if n := brokerSubscribers(b); n != 0 {
		t.Fatalf("退订后订阅者数量 = %d，期望 0", n)
	}
	b.publish("second")
	select {
	case got := <-ch:
		t.Fatalf("退订后不应再收到事件，却收到 %q", got)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestSSEBrokerPublishDoesNotBlockOnFullBuffer 验证慢消费者不阻塞发布方：
// 订阅缓冲满时直接丢事件，publish 立即返回（前端另有兜底轮询自愈）。
func TestSSEBrokerPublishDoesNotBlockOnFullBuffer(t *testing.T) {
	b := newSSEBroker()
	ch := b.subscribe()
	for i := 0; i < cap(ch); i++ {
		b.publish(fmt.Sprintf("e%d", i))
	}
	if len(ch) != cap(ch) {
		t.Fatalf("缓冲长度 = %d，期望 %d", len(ch), cap(ch))
	}

	// 缓冲已满：发布必须立即返回而不是阻塞
	done := make(chan struct{})
	go func() {
		b.publish("overflow")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publish 在订阅者缓冲满时被阻塞")
	}

	// 溢出事件被丢弃：缓冲里仍是前 16 条
	if len(ch) != cap(ch) {
		t.Fatalf("溢出事件应被丢弃，缓冲长度 = %d，期望 %d", len(ch), cap(ch))
	}
	for i := 0; i < cap(ch); i++ {
		if got := <-ch; got == "overflow" {
			t.Fatal("缓冲满时溢出事件不应入队")
		}
	}
}

// TestServerPublishNilBrokerIsSafe 验证 server.publish 在未装配 broker 时不 panic。
func TestServerPublishNilBrokerIsSafe(t *testing.T) {
	s := &server{}
	s.publish("agents") // 未装配 broker 时必须静默返回，不得 panic

	b := newSSEBroker()
	s.broker = b
	ch := b.subscribe()
	s.publish("tasks")
	select {
	case got := <-ch:
		if got != "tasks" {
			t.Fatalf("收到 %q，期望 tasks", got)
		}
	case <-time.After(time.Second):
		t.Fatal("装配 broker 后 publish 未投递")
	}
}

// ---- handleEvents ----

// TestHandleEventsRequiresAdmin 验证 SSE 端点挂在 requireAdmin 之后：
// 未登录或会话无效一律 401，不会建立长连接。
func TestHandleEventsRequiresAdmin(t *testing.T) {
	s, srv := newTestServer(t)
	s.broker = newSSEBroker()

	code, body := doJSON(t, "GET", srv.URL+"/api/events", nil, "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("未登录访问 SSE 应 401，实际 %d: %s", code, body)
	}
	if msg := mustJSON(t, body)["error"]; msg != "未登录或会话已过期" {
		t.Fatalf("错误信息 = %v，期望 未登录或会话已过期", msg)
	}

	// 伪造的会话值同样被拒
	code, body = doJSON(t, "GET", srv.URL+"/api/events", nil, "1.deadbeef", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("无效会话访问 SSE 应 401，实际 %d: %s", code, body)
	}
}

// TestHandleEventsStreamsTopicToClient 端到端验证 SSE 响应头、握手注释与事件帧格式。
func TestHandleEventsStreamsTopicToClient(t *testing.T) {
	s, srv := newTestServer(t)
	b := newSSEBroker()
	s.broker = b

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminSession(s)})
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// 先关连接再关服务，避免 httptest.Server.Close 等待长连接而挂死
	t.Cleanup(func() {
		res.Body.Close()
		cancel()
		srv.CloseClientConnections()
	})

	if res.StatusCode != http.StatusOK {
		t.Fatalf("SSE 连接状态码 = %d，期望 200", res.StatusCode)
	}
	if got := res.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q，期望 text/event-stream", got)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q，期望 no-cache", got)
	}
	if got := res.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q，期望 no", got)
	}

	br := bufio.NewReader(res.Body)
	if frame := readSSEFrame(t, br, 5*time.Second); frame != ": hello\n\n" {
		t.Fatalf("首个帧 = %q，期望 \": hello\\n\\n\"", frame)
	}

	// 等处理器完成订阅后再发布，否则事件会丢在订阅之前
	waitForSubscribers(t, b, 1, 2*time.Second)
	s.publish("agents")
	if frame := readSSEFrame(t, br, 5*time.Second); frame != "data: {\"topic\":\"agents\"}\n\n" {
		t.Fatalf("事件帧 = %q，期望 data: {\"topic\":\"agents\"}", frame)
	}

	// 断开连接后处理器退出，订阅被回收
	res.Body.Close()
	cancel()
	waitForSubscribers(t, b, 0, 3*time.Second)
}

// TestHandleEventsReturnsOnContextCancel 验证请求上下文取消后处理器立即返回，
// 并回收订阅（不残留 goroutine 与订阅者）。
func TestHandleEventsReturnsOnContextCancel(t *testing.T) {
	s, _ := newTestServer(t)
	b := newSSEBroker()
	s.broker = b

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "/api/events", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminSession(s)})

	w := newSSEWriter()
	handler := s.requireAdmin(s.handleEvents)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler(w, req)
	}()

	waitForSubscribers(t, b, 1, 2*time.Second)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("请求上下文取消后 handleEvents 未返回")
	}

	if n := brokerSubscribers(b); n != 0 {
		t.Fatalf("处理器退出后订阅未回收，剩余 %d 个", n)
	}
	code, header := w.snapshot()
	if code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", code)
	}
	if got := header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q，期望 text/event-stream", got)
	}
	if got := header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q，期望 no-cache", got)
	}
	if got := header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q，期望 no", got)
	}
	if body := w.bodySnapshot(); !strings.HasPrefix(body, ": hello\n\n") {
		t.Fatalf("响应体应以握手注释开头，实际 %q", body)
	}
	if n := w.flushCount(); n < 1 {
		t.Fatalf("连接建立后应至少 flush 一次，实际 %d 次", n)
	}
}

// TestHandleEventsWithoutFlusherReturns500 验证 ResponseWriter 不支持流式时
// 直接返回 500，而不是写出一堆无法增量下发的内容。
func TestHandleEventsWithoutFlusherReturns500(t *testing.T) {
	s, _ := newTestServer(t)
	s.broker = newSSEBroker()

	w := &plainWriter{header: make(http.Header)}
	req := httptest.NewRequest("GET", "/api/events", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminSession(s)})
	s.requireAdmin(s.handleEvents)(w, req)

	if w.code != http.StatusInternalServerError {
		t.Fatalf("状态码 = %d，期望 500", w.code)
	}
	m := mustJSON(t, w.body.Bytes())
	if m["error"] != "不支持流式响应" {
		t.Fatalf("错误信息 = %v，期望 不支持流式响应", m["error"])
	}
}
