package server

import (
	"errors"
	"unsafe"

	"bnema.dev/purego"
)

// ProtocolDirection tells whether a logged message is a request (client to
// server) or an event (server to client).
type ProtocolDirection uint8

const (
	ProtocolRequest ProtocolDirection = 0 // WL_PROTOCOL_LOGGER_REQUEST
	ProtocolEvent   ProtocolDirection = 1 // WL_PROTOCOL_LOGGER_EVENT
)

// ProtocolMessage is one request or event seen by a protocol logger, passed
// by value. It borrows libwayland's message and is only valid during the
// callback; do not retain it. Display goroutine only.
//
// Interface, Name, Signature and ArgObjectInterface return strings backed by
// the interface tables, which live for the whole process (generated tables
// are never freed and libwayland-server is never unloaded), so they may be
// kept after the callback without copying.
type ProtocolMessage struct {
	Direction ProtocolDirection
	// msg is a const struct wl_protocol_logger_message * (LP64):
	// {wl_resource *resource; int opcode; const wl_message *message;
	//  int arguments_count; const union wl_argument *arguments}.
	msg unsafe.Pointer
}

const (
	loggerMsgResource = 0
	loggerMsgOpcode   = 8
	loggerMsgMessage  = 16
	loggerMsgArgc     = 24
	loggerMsgArgs     = 32
	// struct wl_object {const wl_interface *; const void *impl; uint32_t id}.
	wlObjectID = 16
	// The public prefix of struct wl_resource (wayland-server.h, kept for
	// deprecated users): {wl_object object; destroy; wl_list link;
	// wl_signal destroy_signal; wl_client *client; ...}. Reading it
	// directly avoids a C call per logged message.
	wlResourceClient = 64
)

func (m ProtocolMessage) ptr(off uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Add(m.msg, off))
}

// Client is the client the message was received from or sent to.
func (m ProtocolMessage) Client() Client {
	res := m.ptr(loggerMsgResource)
	return Client{uintptr(*(*unsafe.Pointer)(unsafe.Add(res, wlResourceClient)))}
}

// ObjectID is the protocol ID of the target object.
func (m ProtocolMessage) ObjectID() uint32 {
	return *(*uint32)(unsafe.Add(m.ptr(loggerMsgResource), wlObjectID))
}

// Interface is the name of the target object's interface.
func (m ProtocolMessage) Interface() string {
	iface := *(*unsafe.Pointer)(m.ptr(loggerMsgResource)) // object.interface
	return staticCString(uintptr(*(*unsafe.Pointer)(iface)))
}

// Opcode is the request or event opcode.
func (m ProtocolMessage) Opcode() uint32 {
	return uint32(*(*int32)(unsafe.Add(m.msg, loggerMsgOpcode)))
}

// Name is the request or event name.
func (m ProtocolMessage) Name() string {
	return staticCString(uintptr(*(*unsafe.Pointer)(m.ptr(loggerMsgMessage))))
}

// Signature is the libwayland signature of the message ("?oii", "2u", ...).
func (m ProtocolMessage) Signature() string {
	return staticCString(uintptr(*(*unsafe.Pointer)(unsafe.Add(m.ptr(loggerMsgMessage), 8))))
}

// ArgCount is the number of arguments.
func (m ProtocolMessage) ArgCount() int { return int(*(*int32)(unsafe.Add(m.msg, loggerMsgArgc))) }

// Arg returns argument i as a raw union wl_argument. Use the Arg accessors
// that match the signature: Uint, Int, Fixed and NewID (a new_id is always
// the numeric ID here), or String and Array, which copy. For object
// arguments use ArgObjectID. Every argument is borrowed: an fd still
// belongs to the request or event being transferred, so a logger must not
// close it (dup it to keep it). Out-of-range i returns 0.
func (m ProtocolMessage) Arg(i int) Arg {
	if i < 0 || i >= m.ArgCount() {
		return 0
	}
	return *(*Arg)(unsafe.Add(m.ptr(loggerMsgArgs), i*8))
}

// ArgObjectID returns the protocol ID of object argument i, 0 for a null
// object. Argument i must be an object ("o") argument: any other type is
// read as a pointer.
func (m ProtocolMessage) ArgObjectID(i int) uint32 {
	a := m.Arg(i)
	if a == 0 {
		return 0
	}
	// The argument is a struct wl_object * owned by libwayland.
	obj := *(*unsafe.Pointer)(unsafe.Pointer(&a))
	return *(*uint32)(unsafe.Add(obj, wlObjectID))
}

// ArgObjectInterface returns the interface name of object argument i, "" for
// a null object. Like ArgObjectID it requires an object argument. Like
// Interface, the string lives for the process.
func (m ProtocolMessage) ArgObjectInterface(i int) string {
	a := m.Arg(i)
	if a == 0 {
		return ""
	}
	obj := *(*unsafe.Pointer)(unsafe.Pointer(&a))
	iface := *(*unsafe.Pointer)(obj) // const struct wl_interface *
	if iface == nil {
		return ""
	}
	return staticCString(uintptr(*(*unsafe.Pointer)(iface)))
}

// staticCString views a NUL-terminated C string that is never freed as a Go
// string, without copying.
func staticCString(p uintptr) string {
	if p == 0 {
		return ""
	}
	b := *(*unsafe.Pointer)(unsafe.Pointer(&p))
	n := 0
	for *(*byte)(unsafe.Add(b, n)) != 0 {
		n++
	}
	return unsafe.String((*byte)(b), n)
}

// ProtocolLogger is a logger added with Display.AddProtocolLogger. Use it
// through the returned pointer; copies share the same registration.
type ProtocolLogger struct{ *loggerState }

type loggerState struct {
	c     uintptr
	token uintptr
	d     *Display
}

// AddProtocolLogger calls fn for every request the display dispatches and
// every event it sends, like wl_display_add_protocol_logger. Requests are
// logged after libwayland validated them and before their handler runs;
// events before they are queued, so an event whose send then fails is still
// logged. Messages libwayland rejects (unknown object, bad opcode) are not
// logged, but the wl_display.error it then sends is.
//
// fn runs on the display goroutine for every message: it must be cheap and
// must not block, nor post events or destroy resources. The message is only
// valid during fn. Calls may nest: an
// event posted from a request handler is logged while the request's own
// callback may still be running further up the stack. Delivering a message
// does not allocate. Display goroutine only, or before Run starts.
func (d *Display) AddProtocolLogger(fn func(ProtocolMessage)) (*ProtocolLogger, error) {
	if fn == nil {
		return nil, errors.New("purego-libwayland: AddProtocolLogger: nil callback")
	}
	if d == nil || d.c == 0 || d.closed.Load() {
		return nil, errors.New("purego-libwayland: AddProtocolLogger: invalid display")
	}
	live.nextLogger++
	token := live.nextLogger
	live.loggers[token] = fn
	c, _, _ := purego.Syscall6(symDisplayAddProtocolLogger, d.c, cbLogger, token, 0, 0, 0)
	if c == 0 {
		delete(live.loggers, token)
		return nil, errors.New("purego-libwayland: wl_display_add_protocol_logger failed")
	}
	st := &loggerState{c: c, token: token, d: d}
	d.loggers[st] = struct{}{}
	return &ProtocolLogger{st}, nil
}

// Remove stops the logger. It must not be called from a logger callback:
// libwayland walks its logger list without a safe iterator. Display goroutine
// only; idempotent, and a no-op after the display was destroyed.
func (l *ProtocolLogger) Remove() {
	if l == nil || l.loggerState == nil || l.c == 0 {
		return
	}
	delete(l.d.loggers, l.loggerState)
	l.remove()
}

func (l *loggerState) remove() {
	delete(live.loggers, l.token)
	purego.Syscall6(symProtocolLoggerDestroy, l.c, 0, 0, 0, 0, 0)
	l.c = 0
}

// protocolLogged is the wl_protocol_logger_func_t of every logger.
func protocolLogged(data uintptr, direction uint32, msg unsafe.Pointer) {
	fn := live.loggers[data]
	if fn == nil || msg == nil {
		return
	}
	fn(ProtocolMessage{Direction: ProtocolDirection(direction), msg: msg})
}
