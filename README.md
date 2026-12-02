# purego-libwayland

Go bindings for libwayland-server without cgo, loaded at runtime through bnema.dev/purego.

## Status

Early v0.x. A server-side libwayland runtime (`server/` package).

## Requirements

Linux, Go 1.27, and `libwayland-server.so.0` at runtime.

## Build

```sh
CGO_ENABLED=0 go build ./...
```

## Protocol bindings

Generated protocol bindings live in [bnema.dev/go-wayland-bindings](https://github.com/bnema/go-wayland-bindings), one package per protocol under `server/<pkg>`, for example `server/xdgshell` and `server/wlrlayershell`. They build on this runtime's `server` package.

## Display integration

`Display.SetGlobalFilter(func(Client, *Global) bool)` controls which clients see
and bind each global; passing `nil` removes the filter. Set it before clients
receive restricted globals. Global handles are stable, including during creation;
filters must not create globals or block. Filter by `g.Interface()` (for example,
`g.Interface() != "xwayland_shell_v1" || c == xwaylandClient`), not a captured
handle assigned by `AddGlobal`: creation can invoke the filter before that
assignment. `Interface()` and `Version()` expose stored metadata without
allocation, including during creation.

`Display.AddFDRW(fd, onReadable, onWritable)` registers a non-blocking fd with
writable interest initially disabled. `Source.SetWritable(true)` arms writable
callbacks after `EAGAIN`; `SetWritable(false)` disarms them when output drains.
Both return errors on registration/update failures. Readable interest remains
active. Callbacks run on the display goroutine with no dispatch allocations.
`AddFD` remains the readable-only API. Hangup/error readiness calls onReadable;
remove the source on EOF/error. The caller owns the original fd.

These APIs, like other libwayland operations, belong on the display's OS-locked
goroutine (use `Do` or `Post` from other goroutines).

## Client errors

`Client.PostImplementationError(msg)` sends `wl_display.error` with code
`implementation` (3) and disconnects the client, for failures that are not a
protocol's own error (for example a resource limit). `msg` is sent verbatim.
It uses `wl_client_post_implementation_error` (libwayland 1.21+) and, on older
libraries, posts the same error on the client's `wl_display` object. It returns
false for a zero `Client`. Display goroutine only.

## Protocol loggers

`Display.AddProtocolLogger(fn)` calls `fn` for every dispatched request and
every sent event (`wl_display_add_protocol_logger`). The `ProtocolMessage` is
valid only during `fn`; its `Interface`, `Name` and `Signature` strings live for
the process, and its arguments (fds included) are borrowed. `wl_display.error`
events are logged too, including errors libwayland posts itself, so a logger
sees the protocol errors that disconnect a client (not hangups or socket
failures). Delivering a message does not allocate. A logger must not block,
post events or destroy resources, and `Remove` must not run inside one.
Protocol payloads can hold user data: filter what you write to logs.
Display goroutine only.

## License

MIT, see `LICENSE`.
