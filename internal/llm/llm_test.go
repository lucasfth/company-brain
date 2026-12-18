package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompleteAndFallback(t *testing.T) {
	var gotAuth, gotModel string
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req request
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotAuth, gotModel = r.Header.Get("api-key"), req.Model
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"promote\":true}"}}]}`))
	}))
	defer ok.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
	}))
	defer down.Close()

	primary := &Client{URL: down.URL + "/v1", Model: "big"}
	backup := &Client{URL: ok.URL + "/v1/", Model: "small", Header: "api-key: k1"}
	if _, err := primary.Complete(context.Background(), "s", "u"); err == nil || !strings.Contains(err.Error(), "overloaded") {
		t.Fatalf("want overloaded, got %v", err)
	}
	out, err := Fallback{primary, backup}.Complete(context.Background(), "s", "u")
	if err != nil || out != `{"promote":true}` || gotAuth != "k1" || gotModel != "small" {
		t.Fatalf("got %q %v auth=%q model=%q", out, err, gotAuth, gotModel)
	}
	if _, err := (Fallback{primary}).Complete(context.Background(), "s", "u"); err == nil {
		t.Fatal("want error when every endpoint fails")
	}
}
