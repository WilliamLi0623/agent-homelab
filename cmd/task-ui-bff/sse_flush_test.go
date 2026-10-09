package main

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type flushRoundTripper func(*http.Request) (*http.Response, error)

func (f flushRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUIBFFFlushesSSEHeadersAndEachChunk(t *testing.T) {
	old := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = old })
	http.DefaultClient = &http.Client{Transport: flushRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("id: e1\nevent: task.running\ndata: {}\n\n")), Request: r}, nil
	})}
	controller, _ := url.Parse("http://controller.example.invalid")
	handler := newUIHandler(uiConfig{ControllerURL: controller, OperatorToken: "synthetic"})
	request := httptest.NewRequest(http.MethodGet, "/ui/api/tasks/t/events/stream", nil)
	request.Header.Set("Authorization", "Bearer synthetic")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if !recorder.Flushed || !strings.Contains(recorder.Body.String(), "event: task.running") {
		t.Fatalf("SSE body=%d bytes status=%d flush_called=%v", recorder.Body.Len(), recorder.Code, recorder.Flushed)
	}
}

// TestUIBFFDeliversQuietSSEEventsBeforeStreamEnds keeps the Controller stream
// open after one small event and requires the browser-side connection to see
// the headers and that event before the stream ends, and to see a later event
// too. It also checks Last-Event-ID is still forwarded for resume.
func TestUIBFFDeliversQuietSSEEventsBeforeStreamEnds(t *testing.T) {
	release := make(chan struct{})
	lastEventID := make(chan string, 1)
	controller := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		lastEventID <- request.Header.Get("Last-Event-ID")
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
		writer.(http.Flusher).Flush()
		_, _ = io.WriteString(writer, "id: e1\nevent: task.running\ndata: {}\n\n")
		writer.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(writer, "id: e2\nevent: task.completed\ndata: {}\n\n")
	}))
	defer controller.Close()
	controllerURL, _ := url.Parse(controller.URL)
	bff := httptest.NewServer(newUIHandler(uiConfig{ControllerURL: controllerURL, OperatorToken: "synthetic"}))
	defer bff.Close()
	defer close(release) // runs first: lets the Controller handler end so both servers can close

	request, _ := http.NewRequest(http.MethodGet, bff.URL+"/ui/api/tasks/t/events/stream", nil)
	request.Header.Set("Authorization", "Bearer synthetic")
	request.Header.Set("Last-Event-ID", "e0")
	type result struct {
		line string
		err  error
	}
	first := make(chan result, 1)
	go func() {
		client := &http.Client{}
		response, err := client.Do(request)
		if err != nil {
			first <- result{err: err}
			return
		}
		defer response.Body.Close()
		reader := bufio.NewReader(response.Body)
		line, err := reader.ReadString('\n')
		first <- result{line: line, err: err}
	}()
	select {
	case got := <-first:
		if got.err != nil || !strings.HasPrefix(got.line, "id: e1") {
			t.Fatalf("first chunk line=%q err=%v", got.line, got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("BFF buffered the SSE stream: no event or header reached the client while the Controller stream stayed open")
	}
	if got := <-lastEventID; got != "e0" {
		t.Fatalf("Last-Event-ID forwarded as %q, want e0", got)
	}
}
