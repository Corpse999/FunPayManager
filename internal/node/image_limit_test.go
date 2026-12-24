package node

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"funpay-manager/internal/nodeapi"
)

// slowWriter — ответ, который клиент не забирает, пока не закрыт release.
type slowWriter struct {
	*httptest.ResponseRecorder
	release chan struct{}
}

func (w slowWriter) Write(b []byte) (int, error) {
	<-w.release
	return w.ResponseRecorder.Write(b)
}

func callBody(method string) *http.Request {
	b, _ := json.Marshal(nodeapi.CallRequest{Method: method})
	return httptest.NewRequest(http.MethodPost, nodeapi.PathCall, strings.NewReader(string(b)))
}

// Картинка до 8 МБ занимает память, пока ответ не отдан панели, поэтому место освобождается только после записи
// ответа. Ожидающие картинки не должны занимать места обычных вызовов.
func TestImageCallsLimited(t *testing.T) {
	var started atomic.Int32
	s := &Server{sem: make(chan struct{}, maxConcurrent), images: make(chan struct{}, maxImages), imageWait: time.Minute, methods: map[string]handler{
		nodeapi.MChatsImage:   func(json.RawMessage) (any, error) { started.Add(1); return "data:", nil },
		nodeapi.MAccountsList: func(json.RawMessage) (any, error) { return []string{}, nil },
	}}
	h := s.Handler()
	const total = maxConcurrent + 8
	release := make(chan struct{})
	recs := make([]*httptest.ResponseRecorder, total)
	var wg sync.WaitGroup
	for i := range recs {
		recs[i] = httptest.NewRecorder()
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.ServeHTTP(slowWriter{recs[i], release}, callBody(nodeapi.MChatsImage))
		}()
	}
	time.Sleep(300 * time.Millisecond)
	if n := started.Load(); n != 4 {
		t.Errorf("одновременно картинок %d, ожидалось 4", n)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, callBody(nodeapi.MAccountsList))
	if rec.Code != http.StatusOK {
		t.Errorf("обычный вызов во время загрузки картинок: %d %s", rec.Code, rec.Body)
	}
	close(release)
	wg.Wait()
	for i, r := range recs {
		if r.Code != http.StatusOK {
			t.Fatalf("картинка %d: %d %s", i, r.Code, r.Body)
		}
	}
}

// Если места долго нет, панель получает понятную ошибку, а не ждёт до собственного таймаута.
func TestImageWaitIsBounded(t *testing.T) {
	s := &Server{sem: make(chan struct{}, maxConcurrent), images: make(chan struct{}, 1), imageWait: 50 * time.Millisecond, methods: map[string]handler{
		nodeapi.MChatsImage: func(json.RawMessage) (any, error) { return "data:", nil },
	}}
	s.images <- struct{}{}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, callBody(nodeapi.MChatsImage))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "слишком много картинок") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	<-s.images
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, callBody(nodeapi.MChatsImage))
	if !strings.Contains(rec.Body.String(), "data:") || len(s.images) != 0 || len(s.sem) != 0 {
		t.Fatalf("%s, занято мест: %d и %d", rec.Body, len(s.images), len(s.sem))
	}
}
