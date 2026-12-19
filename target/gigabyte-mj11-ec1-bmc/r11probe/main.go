// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Command r11probe checks the resilience primitives cairn relies on under
// GOOS=tamago on the ARM1176 of the MJ11-EC1 BMC: recovering from faults,
// SetCrashOutput, pprof labels, the goroutineleak profile and the flight
// recorder. It prints one "R11 <name>: PASS|FAIL|XFAIL|INFO ..." line per check,
// XFAIL for what is known not to work, and a result line that says ok if nothing
// else failed. The summary repeats forever, so that a capture started late still
// sees it. CI only builds the probe, it is run and read by hand.
//
// This package is only meant to be used with
// `GOOS=tamago GOARCH=arm GOARM=6,softfloat`.

//go:build tamago

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"runtime/trace"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	tboard "github.com/usbarmory/tamago/board/gigabyte/mj11ec1bmc"
)

var (
	sink    atomic.Uint32
	results []string
	counts  = map[string]int{}
)

func record(name, verdict, format string, args ...any) {
	line := fmt.Sprintf("R11 %s: %s %s", name, verdict, fmt.Sprintf(format, args...))
	results = append(results, line)
	counts[verdict]++
	fmt.Println(line)
}

func report(name string, ok bool, format string, args ...any) {
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
	}
	record(name, verdict, format, args...)
}

// reportXfail reports a check that is known to fail. It is a FAIL if it works,
// as what relies on the failure has to change then.
func reportXfail(name string, ok bool, format string, args ...any) {
	verdict := "XFAIL"
	if ok {
		verdict = "FAIL"
		format = "works, which was not expected: " + format
	}
	record(name, verdict, format, args...)
}

func info(name, format string, args ...any) { record(name, "INFO", format, args...) }

// result sums up the checks.
func result() string {
	verdict := "ok"
	if counts["FAIL"] > 0 {
		verdict = "FAILED"
	}
	return fmt.Sprintf("R11 RESULT %s: %d PASS, %d FAIL, %d XFAIL (expected), %d INFO",
		verdict, counts["PASS"], counts["FAIL"], counts["XFAIL"], counts["INFO"])
}

func begin(name string) { fmt.Printf("R11 BEGIN %s\n", name) }

// recovered runs fn on its own goroutine and returns what it panicked with,
// or nil when fn returned.
func recovered(fn func()) (r any) {
	done := make(chan any)
	go func() {
		defer func() { done <- recover() }()
		fn()
	}()
	return <-done
}

func at(addr uintptr) *uint32 { return (*uint32)(unsafe.Add(unsafe.Pointer(nil), addr)) }

func nilRead()   { sink.Store(*at(0)) }
func nilWrite()  { *at(0) = 1 }
func lowRead()   { sink.Store(*at(0x800)) }
func lowWrite()  { *at(0x800) = 1 }
func copyFault() { copy(make([]byte, 16), unsafe.Slice((*byte)(unsafe.Pointer(at(0x800))), 16)) }

func jumpTo(addr uintptr) {
	c := &struct{ pc uintptr }{addr}
	(*(*func())(unsafe.Pointer(&c)))()
}

func jumpNil()  { jumpTo(0) }
func jumpHeap() { jumpTo(uintptr(unsafe.Pointer(&make([]uint32, 64)[0]))) }

func describe(r any) string {
	_, isErr := r.(runtime.Error)
	return fmt.Sprintf("%T %q runtime.Error=%v", r, fmt.Sprint(r), isErr)
}

func faults() {
	cases := []struct {
		name string
		fn   func()
	}{
		{"nil-read", nilRead},
		{"nil-write", nilWrite},
		{"low-read", lowRead},
		{"low-write", lowWrite},
		{"fault-in-memmove", copyFault},
		{"jump-nil", jumpNil},
		{"jump-xn-heap", jumpHeap},
	}
	for _, panicOnFault := range []bool{false, true} {
		for _, c := range cases {
			name := fmt.Sprintf("fault/%s/paniconfault=%v", c.name, panicOnFault)
			begin(name)
			prev := debug.SetPanicOnFault(panicOnFault)
			r := recovered(func() {
				debug.SetPanicOnFault(panicOnFault)
				c.fn()
			})
			debug.SetPanicOnFault(prev)
			report(name, r != nil, "%s", describe(r))
		}
	}
}

// faultLoop checks that the runtime stays sound across many recovered faults.
func faultLoop() {
	const n = 2000
	begin("fault/loop")
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	ok := 0
	for i := range n {
		fn := nilRead
		if i%2 == 1 {
			fn = lowWrite
		}
		if recovered(fn) != nil {
			ok++
		}
		if i%500 == 0 {
			runtime.GC()
		}
	}
	elapsed := time.Since(start)
	runtime.GC()
	runtime.ReadMemStats(&after)
	report("fault/loop", ok == n, "%d of %d recovered, %s each, heap %d -> %d KiB, goroutines %d",
		ok, n, elapsed/n, before.HeapAlloc>>10, after.HeapAlloc>>10, runtime.NumGoroutine())
}

// faultDefers checks that a fault unwinds through deferred calls, and that
// concurrent goroutines fault independently.
func faultDefers() {
	begin("fault/defers")
	var order []string
	r := recovered(func() {
		defer func() { order = append(order, "outer") }()
		func() {
			defer func() { order = append(order, "inner") }()
			nilRead()
		}()
	})
	report("fault/defers", r != nil && strings.Join(order, ",") == "inner,outer", "order %v", order)

	begin("fault/concurrent")
	const g = 8
	res := make(chan bool, g)
	for range g {
		go func() {
			ok := true
			for range 50 {
				ok = ok && recovered(nilWrite) != nil
				runtime.Gosched()
			}
			res <- ok
		}()
	}
	ok := true
	for range g {
		ok = ok && <-res
	}
	report("fault/concurrent", ok, "%d goroutines x 50 faults", g)
}

func crashOutput() {
	begin("crashoutput/os-file")
	var err error
	r := recovered(func() {
		f := os.NewFile(3, "crash")
		err = debug.SetCrashOutput(f, debug.CrashOptions{})
	})
	// No parent process hands down a descriptor on tamago, so 3 is not open.
	reportXfail("crashoutput/os-file", err == nil && r == nil, "SetCrashOutput on an *os.File: error %v, panic %v", err, r)
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{})

	begin("crashoutput/ramfs-file")
	r = recovered(func() {
		f, ferr := os.Create("/crash.log")
		if ferr == nil {
			err = debug.SetCrashOutput(f, debug.CrashOptions{})
			_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		} else {
			err = ferr
		}
	})
	info("crashoutput/ramfs-file", "SetCrashOutput on a file of the in-heap file system: error %v, panic %v; the runtime cannot write to it while crashing (write1 takes fd 1 and 2 only)", err, r)

	begin("crashoutput/retained")
	ret := tboard.Retained()
	info("crashoutput/retained", "retained RAM at %p, %d KiB; cairn captures crash output with the console tee instead", &ret[0], len(ret)>>10)
}

func labels() {
	begin("labels")
	ctx := pprof.WithLabels(context.Background(), pprof.Labels("supervise.path", "r11/probe"))
	v, ok := pprof.Label(ctx, "supervise.path")
	report("labels/api", ok && v == "r11/probe", "Label = %q", v)

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		pprof.SetGoroutineLabels(ctx)
		<-stop
	}()
	runtime.Gosched()
	time.Sleep(10 * time.Millisecond)

	var prof bytes.Buffer
	err := pprof.Lookup("goroutine").WriteTo(&prof, 1)
	report("labels/profile-text", err == nil && strings.Contains(prof.String(), "r11/probe"), "err %v, %d bytes", err, prof.Len())

	buf := make([]byte, 64<<10)
	n := runtime.Stack(buf, true)
	var line string
	for l := range strings.SplitSeq(string(buf[:n]), "\n") {
		if strings.Contains(l, "r11/probe") {
			line = l
		}
	}
	report("labels/traceback", line != "", "goroutine header: %s", line)
	close(stop)
	<-done
}

func leaks() {
	begin("goroutineleak")
	base := runtime.NumGoroutine()
	for range 3 {
		ch := make(chan int)
		go func() { <-ch }()
	}
	var prof bytes.Buffer
	var err error
	start := time.Now()
	for range 3 {
		runtime.GC()
	}
	if p := pprof.Lookup("goroutineleak"); p == nil {
		err = fmt.Errorf("no goroutineleak profile")
	} else {
		err = p.WriteTo(&prof, 1)
	}
	elapsed := time.Since(start)
	report("goroutineleak", err == nil && prof.Len() > 0 && strings.Contains(prof.String(), "leaks"), "err %v, goroutines %d -> %d, %s for 3 GCs and the profile",
		err, base, runtime.NumGoroutine(), elapsed)
	fmt.Printf("R11 goroutineleak profile:\n%s", firstLines(prof.String(), 12))
}

func firstLines(s string, n int) string {
	lines := strings.SplitAfter(s, "\n")
	return strings.Join(lines[:min(n, len(lines))], "")
}

// pingPong is a scheduler-bound workload: every message is a goroutine switch.
func pingPong(rounds int) time.Duration {
	a, b := make(chan int), make(chan int)
	go func() {
		for v := range a {
			b <- v + 1
		}
		close(b)
	}()
	start := time.Now()
	for i := range rounds {
		a <- i
		<-b
	}
	elapsed := time.Since(start)
	close(a)
	return elapsed
}

func clockCost() {
	begin("clock")
	const n = 20000
	start := time.Now()
	for range n {
		sink.Store(uint32(time.Now().UnixNano()))
	}
	info("clock", "time.Now %s per call", time.Since(start)/n)
}

func flightRecorder() {
	const rounds = 20000
	begin("flightrecorder")
	pingPong(1000)
	base := pingPong(rounds)

	var before, during runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	fr := trace.NewFlightRecorder(trace.FlightRecorderConfig{MinAge: 5 * time.Second, MaxBytes: 256 << 10})
	var err error
	r := recovered(func() { err = fr.Start() })
	if r != nil || err != nil {
		report("flightrecorder/start", false, "err %v, panic %v", err, r)
		return
	}
	traced := pingPong(rounds)
	runtime.ReadMemStats(&during)

	var buf bytes.Buffer
	wstart := time.Now()
	n, err := fr.WriteTo(&buf)
	wrote := time.Since(wstart)
	fr.Stop()
	report("flightrecorder/start", true, "running")
	report("flightrecorder/dump", err == nil && n > 0, "err %v, %d bytes in %s, header %q", err, n, wrote, firstLines(buf.String(), 1)[:min(8, buf.Len())])
	info("flightrecorder/cost", "ping-pong %s/op untraced, %s/op traced (%.2fx), heap %d -> %d KiB",
		base/rounds, traced/rounds, float64(traced)/float64(base), before.HeapInuse>>10, during.HeapInuse>>10)

	after := pingPong(rounds)
	info("flightrecorder/stopped", "ping-pong %s/op after Stop", after/rounds)
}

func main() {
	go tboard.ARM.ServiceInterrupts(tboard.VIC.Service)
	fmt.Printf("R11 probe: %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	faults()
	faultLoop()
	faultDefers()
	crashOutput()
	labels()
	leaks()
	clockCost()
	flightRecorder()
	fmt.Println(result())
	fmt.Println("R11 DONE")

	for {
		fmt.Println("R11 SUMMARY")
		for _, l := range results {
			fmt.Println(l)
		}
		fmt.Println(result())
		fmt.Println("R11 END")
		time.Sleep(10 * time.Second)
	}
}
