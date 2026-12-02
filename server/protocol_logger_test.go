package server

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// loggedMsg is a copy of one ProtocolMessage taken inside the callback.
type loggedMsg struct {
	dir       ProtocolDirection
	client    Client
	iface     string
	id        uint32
	opcode    uint32
	name, sig string
	argc      int
	u0, u1    uint32
	objID     uint32
	objIface  string
	str       string
}

func copyMsg(m ProtocolMessage) loggedMsg {
	l := loggedMsg{dir: m.Direction, client: m.Client(), iface: m.Interface(), id: m.ObjectID(), opcode: m.Opcode(), name: m.Name(), sig: m.Signature(), argc: m.ArgCount()}
	if l.argc > 0 {
		l.u0 = m.Arg(0).Uint()
	}
	return l
}

// The logger callbacks append to a slice on the display goroutine; tests
// read it inside e.do, after the messages of interest were handled.
func (e *rtEnv) logged(t *testing.T, got *[]loggedMsg) []loggedMsg {
	t.Helper()
	var out []loggedMsg
	e.do(t, func() { out = append(out, *got...) })
	return out
}

// A request is logged before its handler runs; an event posted from the
// handler is logged from inside the request's own callback chain, and both
// keep their own message.
func TestProtocolLoggerSeesRequestsAndEvents(t *testing.T) {
	iface := rtInterface(t, "protocol_logger_test")
	e := newRTEnv(t)
	var got []loggedMsg
	var logger *ProtocolLogger
	var err error
	e.do(t, func() {
		logger, err = e.d.AddProtocolLogger(func(m ProtocolMessage) {
			l := copyMsg(m)
			if l.name == "all" {
				l.objID, l.objIface, l.str = m.ArgObjectID(5), m.ArgObjectInterface(5), m.Arg(3).String()
			}
			got = append(got, l)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	nulls := func(r *Resource) {
		var p runtime.Pinner
		defer p.Unpin()
		r.PostEvent(1, String(&p, "", true), Object(nil), Array(&p, nil))
	}
	var handled int // logged messages seen when the handler ran
	handler := func(r *Resource, opcode uint32, args []Arg) { handled = len(got); nulls(r) }
	r := e.resource(t, iface, 2, handler)
	// all(i, u, f, s, a, o=2, n=3): the object argument is the resource itself.
	e.send(t, wireMsg(2, 0, i32(-1), u32(42), i32(0), wireString("hi"), wireArray(nil), u32(2), u32(3)))
	if _, ok := readEvent(t, e.peer); !ok {
		t.Fatal("EOF before event")
	}
	msgs := e.logged(t, &got)
	if len(msgs) != 2 || handled != 1 {
		t.Fatalf("logged %+v, %d before the handler; want request then event", msgs, handled)
	}
	req, ev := msgs[0], msgs[1]
	if req.dir != ProtocolRequest || req.client != e.client || req.iface != iface.Name || req.id != 2 || req.opcode != 0 ||
		req.name != "all" || req.sig != "iufsaon" || req.argc != 7 || req.u0 != uint32(0xffffffff) ||
		req.objID != 2 || req.objIface != iface.Name || req.str != "hi" {
		t.Fatalf("request logged as %+v", req)
	}
	if ev.dir != ProtocolEvent || ev.client != e.client || ev.iface != iface.Name || ev.id != 2 || ev.opcode != 1 || ev.name != "nulls" || ev.argc != 3 {
		t.Fatalf("event logged as %+v", ev)
	}
	// Remove through a copy of the handle: the original sees it removed, and
	// removing again or closing the display does not destroy it twice.
	e.do(t, func() {
		cp := *logger
		cp.Remove()
		logger.Remove()
		if len(e.d.loggers) != 0 || len(live.loggers) != 0 {
			t.Errorf("logger still registered: display %d live %d", len(e.d.loggers), len(live.loggers))
		}
		nulls(r)
	})
	if _, ok := readEvent(t, e.peer); !ok {
		t.Fatal("EOF before event")
	}
	if msgs := e.logged(t, &got); len(msgs) != 2 {
		t.Fatalf("logged after Remove: %+v", msgs[2:])
	}
}

// A protocol error is logged as the wl_display.error event before libwayland
// destroys the client, even for errors libwayland posts on its own.
func TestProtocolLoggerSeesDisplayError(t *testing.T) {
	e := newRTEnv(t)
	var got []loggedMsg
	destroyedAt := -1 // logged messages when the client was destroyed
	gone := make(chan struct{})
	e.do(t, func() {
		if _, err := e.d.AddProtocolLogger(func(m ProtocolMessage) {
			l := copyMsg(m)
			if l.iface == "wl_display" && l.name == "error" {
				l.objID, l.u1, l.str = m.ArgObjectID(0), m.Arg(1).Uint(), m.Arg(2).String()
			}
			got = append(got, l)
		}); err != nil {
			t.Error(err)
		}
		e.client.OnDestroy(func() { destroyedAt = len(got); close(gone) })
	})
	// A request on an object that does not exist.
	e.send(t, wireMsg(77, 0))
	waitFor(t, gone, "client destroy")
	msgs := e.logged(t, &got)
	if destroyedAt < 1 || len(msgs) < 1 {
		t.Fatalf("logged %+v, %d before destroy", msgs, destroyedAt)
	}
	// The first message is wl_display.error(wl_display#1, invalid_object, ...).
	const invalidObject = 0
	l := msgs[0]
	if l.dir != ProtocolEvent || l.client != e.client || l.iface != "wl_display" || l.name != "error" || l.objID != 1 || l.u1 != invalidObject || l.str == "" {
		t.Fatalf("error logged as %+v", l)
	}
}

func TestProtocolLoggerErrors(t *testing.T) {
	d, err := NewDisplay()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddProtocolLogger(nil); err == nil {
		t.Fatal("nil callback accepted")
	}
	l, err := d.AddProtocolLogger(func(ProtocolMessage) {})
	if err != nil {
		t.Fatal(err)
	}
	d.Close() // destroys the logger with the display
	if l.c != 0 || len(live.loggers) != 0 {
		t.Fatalf("logger not released: c=%#x live=%d", l.c, len(live.loggers))
	}
	l.Remove() // no-op after the display is gone
	if _, err := d.AddProtocolLogger(func(ProtocolMessage) {}); err == nil {
		t.Fatal("logger added to a closed display")
	}
}

var loggedCount int

func TestProtocolLoggerAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector allocates in the background")
	}
	iface := &Interface{Name: "protocol_logger_alloc_test", Version: 1, Requests: []Message{{Name: "request", Signature: "uuu"}}, Events: []Message{{Name: "event", Signature: "uuu"}}}
	d, r := hotDisplay(t, iface, hotHandler)
	var allocs float64
	loggedCount = 0
	if !d.Do(func() {
		if _, err := d.AddProtocolLogger(func(m ProtocolMessage) {
			loggedCount++
			hotSink += m.ObjectID() + m.Opcode() + uint32(len(m.Interface())+len(m.Name())) + m.Arg(0).Uint() + uint32(m.Client().c)
		}); err != nil {
			t.Error(err)
			return
		}
		// Events go through the logger; flush between runs so the
		// connection buffer never fills.
		allocs = testing.AllocsPerRun(100, func() {
			r.PostEvent(0, Uint(1), Uint(2), Uint(3))
			wlDisplayFlushClients(d.c)
		})
	}) {
		t.Fatal("display stopped")
	}
	if allocs != 0 {
		t.Fatalf("PostEvent with a logger: %g allocs, want 0", allocs)
	}
	if loggedCount != 101 { // AllocsPerRun runs once more to warm up
		t.Fatalf("logger ran %d times, want 101", loggedCount)
	}
}

// benchmarkEvents posts events to a peer the loop drains every 64 events,
// with and without a protocol logger, to measure the logger's cost.
func benchmarkEvents(b *testing.B, name string, logged bool) {
	iface := &Interface{Name: name, Version: 1, Events: []Message{{Name: "event", Signature: "uuu"}}}
	if err := NewInterfaces(iface); err != nil {
		b.Fatal(err)
	}
	d, err := NewDisplay()
	if err != nil {
		b.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			b.Error(err)
		}
	}()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = unix.Close(fds[1]) }()
	adopted := false
	defer func() {
		if !adopted {
			_ = unix.Close(fds[0])
		}
	}()
	if err := unix.SetNonblock(fds[1], true); err != nil {
		b.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	count := 0
	if !d.Do(func() {
		c, err := d.CreateClient(fds[0])
		if err != nil {
			b.Error(err)
			return
		}
		adopted = true
		r, err := c.CreateResource(iface, 1, 2, nil)
		if err != nil {
			b.Error(err)
			return
		}
		if logged {
			fn := func(m ProtocolMessage) { count++; hotSink += m.ObjectID() + m.Opcode() }
			if strings.HasSuffix(name, "_accessors") {
				fn = func(m ProtocolMessage) {
					count++
					hotSink += m.ObjectID() + uint32(m.Client().c) + uint32(m.Direction)
					if m.Interface() == "wl_display" && m.Name() == "error" {
						hotSink++
					}
				}
			}
			if _, err := d.AddProtocolLogger(fn); err != nil {
				b.Error(err)
				return
			}
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			r.PostEvent(0, Uint(1), Uint(2), Uint(3))
			if i&63 == 63 {
				wlDisplayFlushClients(d.c)
				for {
					if n, _ := unix.Read(fds[1], buf); n <= 0 {
						break
					}
				}
			}
		}
		b.StopTimer()
	}) {
		b.Fatal("display stopped")
	}
	if logged && count != b.N {
		b.Fatalf("logger ran %d times for %d events", count, b.N)
	}
}

func BenchmarkEventsUnlogged(b *testing.B) { benchmarkEvents(b, "bench_events_unlogged", false) }
func BenchmarkEventsLogged(b *testing.B)   { benchmarkEvents(b, "bench_events_logged", true) }

// BenchmarkEventsLoggedAccessors reads what a per-client trace reads.
func BenchmarkEventsLoggedAccessors(b *testing.B) {
	benchmarkEvents(b, "bench_events_logged_accessors", true)
}
