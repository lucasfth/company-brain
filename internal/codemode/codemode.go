// Package codemode runs short, read-only JavaScript programs that an agent
// writes to combine several searches and reads in one tool call ("code
// mode"). The guest has no filesystem, network, timers or host access: the
// only way out is call(op, args), which the host maps to permission-checked
// store operations.
package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/metrics"
	"sort"
	"strings"
	"time"

	"github.com/dop251/goja"
)

// Limits bound one run.
type Limits struct {
	Timeout   time.Duration // wall clock for the whole run
	MaxCalls  int           // call() invocations
	MaxOutput int           // bytes of JSON result
	MaxLogs   int           // console.log lines kept
	MaxCode   int           // bytes of source
}

// DefaultLimits suit interactive agent use.
var DefaultLimits = Limits{Timeout: 5 * time.Second, MaxCalls: 50, MaxOutput: 200_000, MaxLogs: 100, MaxCode: 20_000}

// Op handles call(name, args). args is the guest's argument object decoded
// from JSON; the result must be JSON-serialisable.
type Op func(ctx context.Context, args map[string]any) (any, error)

// Result is what the guest produced.
type Result struct {
	Output any      `json:"output" jsonschema:"the JSON value the guest program returned"`
	Logs   []string `json:"logs,omitempty"`
	Calls  int      `json:"calls"`
}

// ErrGuest marks failures caused by the guest program (syntax errors,
// exceptions, limits). Their message is safe to return to the caller.
var ErrGuest = errors.New("code error")

// maxAlloc caps the length of strings and arrays built in one step, so a
// one-liner like "x".repeat(1e9) cannot exhaust host memory.
const maxAlloc = 1 << 20

// slots caps concurrent runs so a burst of programs cannot hog the CPUs or
// add up to a large heap.
var slots = make(chan struct{}, 4)

// heapBudget is how far the live heap may grow during a run before the run
// is stopped. goja has no per-VM memory accounting, so this is measured
// process-wide; with at most len(slots) runs at a time it is a coarse but
// effective guard.
const heapBudget = 256 << 20

// Run executes code as the body of an async function and returns its value.
func Run(ctx context.Context, code string, ops map[string]Op, lim Limits) (*Result, error) {
	if len(code) > lim.MaxCode {
		return nil, fmt.Errorf("%w: code is %d bytes, limit %d", ErrGuest, len(code), lim.MaxCode)
	}
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: server busy, try again", ErrGuest)
	}

	vm := goja.New()
	vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
	res := &Result{}
	stop := context.AfterFunc(ctx, func() { vm.Interrupt("time limit exceeded") })
	defer stop()
	go watchHeap(ctx, vm)

	guard := func(n int64) {
		if n > maxAlloc {
			panic(vm.NewTypeError(fmt.Sprintf("size %d exceeds limit %d", n, maxAlloc)))
		}
	}
	if err := harden(vm, guard); err != nil {
		return nil, err
	}

	console := vm.NewObject()
	_ = console.Set("log", func(c goja.FunctionCall) goja.Value {
		if len(res.Logs) < lim.MaxLogs {
			parts := make([]string, len(c.Arguments))
			for i, a := range c.Arguments {
				parts[i] = a.String()
			}
			line := strings.Join(parts, " ")
			if len(line) > 2000 {
				line = line[:2000] + "…"
			}
			res.Logs = append(res.Logs, line)
		}
		return goja.Undefined()
	})
	_ = vm.Set("console", console)

	_ = vm.Set("call", func(c goja.FunctionCall) goja.Value {
		p, resolve, reject := vm.NewPromise()
		name := c.Argument(0).String()
		op, ok := ops[name]
		switch {
		case !ok:
			_ = reject(vm.NewTypeError("unknown op " + name + "; available: " + opNames(ops)))
		case res.Calls >= lim.MaxCalls:
			_ = reject(vm.NewTypeError(fmt.Sprintf("call limit %d reached", lim.MaxCalls)))
		default:
			res.Calls++
			args := map[string]any{}
			if a := c.Argument(1); !goja.IsUndefined(a) && !goja.IsNull(a) {
				b, err := json.Marshal(a.Export())
				if err == nil {
					err = json.Unmarshal(b, &args)
				}
				if err != nil {
					_ = reject(vm.NewTypeError("args must be an object"))
					return vm.ToValue(p)
				}
			}
			out, err := op(ctx, args)
			if err != nil {
				e, _ := vm.New(vm.Get("Error"), vm.ToValue(err.Error()))
				_ = reject(e)
				return vm.ToValue(p)
			}
			// Round-trip through JSON so the guest sees plain objects
			// with the same field names as the regular tools.
			b, err := json.Marshal(out)
			if err != nil {
				_ = reject(vm.NewGoError(err))
				return vm.ToValue(p)
			}
			var plain any
			_ = json.Unmarshal(b, &plain)
			_ = resolve(vm.ToValue(plain))
		}
		return vm.ToValue(p)
	})

	v, err := vm.RunString("(async () => {\n" + code + "\n})()")
	if err != nil {
		return nil, guestErr(err)
	}
	p, ok := v.Export().(*goja.Promise)
	if !ok {
		return nil, fmt.Errorf("%w: internal: no promise", ErrGuest)
	}
	switch p.State() {
	case goja.PromiseStatePending:
		// Every host call resolves synchronously, so a pending promise
		// means the guest awaited something that never settles.
		return nil, fmt.Errorf("%w: program awaited a promise that never settles", ErrGuest)
	case goja.PromiseStateRejected:
		return nil, fmt.Errorf("%w: %s", ErrGuest, describe(p.Result()))
	}
	out := p.Result()
	var exported any
	if out != nil && !goja.IsUndefined(out) {
		exported = out.Export()
	}
	b, err := json.Marshal(exported)
	if err != nil {
		return nil, fmt.Errorf("%w: result is not JSON-serialisable: %v", ErrGuest, err)
	}
	if len(b) > lim.MaxOutput {
		return nil, fmt.Errorf("%w: result is %d bytes, limit %d; return less", ErrGuest, len(b), lim.MaxOutput)
	}
	_ = json.Unmarshal(b, &res.Output)
	return res, nil
}

// harden caps the built-ins that can allocate a lot in a single step.
// Gradual growth in a loop is caught by the heap watchdog in Run.
func harden(vm *goja.Runtime, guard func(int64)) error {
	wrap := func(proto, method string, size func(this goja.Value, args []goja.Value) int64) {
		obj := vm.Get(proto).ToObject(vm).Get("prototype").ToObject(vm)
		orig, _ := goja.AssertFunction(obj.Get(method))
		_ = obj.Set(method, func(c goja.FunctionCall) goja.Value {
			guard(size(c.This, c.Arguments))
			v, err := orig(c.This, c.Arguments...)
			if err != nil {
				panic(err)
			}
			return v
		})
	}
	arg := func(args []goja.Value, i int) int64 {
		if i < len(args) {
			return args[i].ToInteger()
		}
		return 0
	}
	wrap("String", "repeat", func(t goja.Value, a []goja.Value) int64 { return int64(len(t.String())) * arg(a, 0) })
	wrap("String", "padStart", func(t goja.Value, a []goja.Value) int64 { return arg(a, 0) })
	wrap("String", "padEnd", func(t goja.Value, a []goja.Value) int64 { return arg(a, 0) })
	_, err := vm.RunString(`(() => {
	const A = Array, lim = ` + fmt.Sprint(maxAlloc) + `;
	const chk = (args) => { if (args.length === 1 && typeof args[0] === "number" && args[0] > lim) throw new RangeError("array too large"); };
	globalThis.Array = new Proxy(A, {
		construct(t, args) { chk(args); return Reflect.construct(t, args); },
		apply(t, self, args) { chk(args); return Reflect.apply(t, self, args); },
	});
})()`)
	return err
}

func guestErr(err error) error {
	var ie *goja.InterruptedError
	if errors.As(err, &ie) {
		return fmt.Errorf("%w: %v", ErrGuest, ie.Value())
	}
	var ex *goja.Exception
	if errors.As(err, &ex) {
		return fmt.Errorf("%w: %s", ErrGuest, describe(ex.Value()))
	}
	return fmt.Errorf("%w: %v", ErrGuest, err)
}

// describe renders a thrown value. Go errors from ops pass through their
// message, which the caller has already made public-safe.
func describe(v goja.Value) string {
	if v == nil {
		return "unknown error"
	}
	if o, ok := v.(*goja.Object); ok {
		if ge, ok := o.Export().(error); ok {
			return ge.Error()
		}
		if m := o.Get("message"); m != nil && !goja.IsUndefined(m) {
			if n := o.Get("name"); n != nil && !goja.IsUndefined(n) {
				return n.String() + ": " + m.String()
			}
			return m.String()
		}
	}
	return v.String()
}

func opNames(ops map[string]Op) string {
	names := make([]string, 0, len(ops))
	for n := range ops {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func heapLive() uint64 {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// watchHeap interrupts the VM when the heap grows past heapBudget.
func watchHeap(ctx context.Context, vm *goja.Runtime) {
	base := heapLive()
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if heapLive() > base+heapBudget {
				vm.Interrupt("memory limit exceeded")
				return
			}
		}
	}
}
