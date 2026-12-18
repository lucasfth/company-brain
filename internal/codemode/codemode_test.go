package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

var testOps = map[string]Op{
	"echo": func(_ context.Context, a map[string]any) (any, error) { return a, nil },
	"hits": func(_ context.Context, a map[string]any) (any, error) {
		return []struct {
			Path  string  `json:"path"`
			Score float32 `json:"score"`
		}{{"company/a.md", 0.9}, {"company/b.md", 0.4}}, nil
	},
	"fail": func(context.Context, map[string]any) (any, error) { return nil, errors.New("access denied") },
}

func run(t *testing.T, code string) (*Result, error) {
	t.Helper()
	lim := DefaultLimits
	lim.Timeout = 2 * time.Second
	return Run(context.Background(), code, testOps, lim)
}

func TestRunCombinesCalls(t *testing.T) {
	r, err := run(t, `
		const h = await call("hits", {});
		const e = await call("echo", {path: h[0].path, n: 2});
		console.log("found", h.length);
		return {top: e.path, n: e.n, paths: h.filter(x => x.score > 0.5).map(x => x.path)};`)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Top   string
		N     int
		Paths []string
	}
	b, _ := json.Marshal(r.Output)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Top != "company/a.md" || out.N != 2 || len(out.Paths) != 1 || r.Calls != 2 || len(r.Logs) != 1 || r.Logs[0] != "found 2" {
		t.Fatalf("got %+v %+v", out, r)
	}
}

func TestRunErrors(t *testing.T) {
	cases := map[string]struct{ code, want string }{
		"syntax":       {`return {`, "SyntaxError"},
		"throw":        {`throw new Error("boom")`, "boom"},
		"op error":     {`return await call("fail", {})`, "access denied"},
		"caught":       {`try { await call("fail") } catch (e) { if (e.message !== "access denied" || !(e instanceof Error)) throw e; return "ok" }`, ""},
		"unknown op":   {`return await call("rm", {})`, "available: echo, fail, hits"},
		"infinite":     {`while (true) {}`, "time limit"},
		"never settle": {`await new Promise(() => {})`, "never settles"},
		"repeat bomb":  {`return "x".repeat(1e9).length`, "exceeds limit"},
		"array bomb":   {`return new Array(1e9).length`, "too large"},
		"call limit":   {`for (let i = 0; i < 60; i++) await call("echo", {}); return 1`, "call limit"},
		"big output":   {`const a = []; for (let i = 0; i < 1000; i++) a.push("y".repeat(1000)); return a`, "return less"},
		"heap growth":  {`const a = []; for (;;) a.push({s: "z".repeat(1000) + Math.random()})`, "limit exceeded"},
		"no host":      {`return [typeof require, typeof process, typeof fetch, typeof setTimeout].join()`, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r, err := run(t, c.code)
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if name == "no host" && r.Output != "undefined,undefined,undefined,undefined" {
					t.Fatalf("host object exposed: %s", r.Output)
				}
				return
			}
			if !errors.Is(err, ErrGuest) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want ErrGuest containing %q, got %v", c.want, err)
			}
		})
	}
}

func TestRunCodeSize(t *testing.T) {
	if _, err := run(t, strings.Repeat(" ", 20_001)); !errors.Is(err, ErrGuest) {
		t.Fatal(err)
	}
}
