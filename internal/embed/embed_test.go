package embed

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClient(t *testing.T) {
	var gotAuth, gotKey string
	var gotIn []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			http.NotFound(w, r)
			return
		}
		gotAuth, gotKey = r.Header.Get("Authorization"), r.Header.Get("api-key")
		var req request
		json.NewDecoder(r.Body).Decode(&req)
		gotIn = append(gotIn, req.Input...)
		var resp response
		// Answer out of order to check index handling.
		for i := len(req.Input) - 1; i >= 0; i-- {
			resp.Data = append(resp.Data, struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			}{i, []float32{float32(len(req.Input[i]))}})
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL + "/v1/", Model: "m", APIKey: "k", Header: "api-key: az", QueryPrefix: "query: ", Batch: 2}
	v, err := c.Embed(context.Background(), []string{"a", "bb", "ccc"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(v) != 3 || v[0][0] != 8 || v[2][0] != 10 {
		t.Fatalf("vectors: %v", v)
	}
	if gotAuth != "Bearer k" || gotKey != "az" || gotIn[0] != "query: a" {
		t.Fatalf("auth %q key %q in %v", gotAuth, gotKey, gotIn)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		w.Write([]byte(`{"error":{"message":"slow down"}}`))
	}))
	defer bad.Close()
	if _, err := (&Client{URL: bad.URL, Model: "m"}).Embed(context.Background(), []string{"x"}, false); err == nil {
		t.Fatal("want error on 429")
	}
}
