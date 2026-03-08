# go-imap Backend Adapter

> Shamelessly vibe-coded.

This library provides an adapter that wraps a **v1 forked `backend.Backend`** (from `github.com/foxcpp/go-imap`) and exposes it as a **v2 `imapserver.Session`** (from `github.com/emersion/go-imap/v2`), enabling v1 backend implementations to be used with the v2 IMAP server.

## Features

- **IMAP4rev1-compatible**: Implements the full IMAP4rev1 specification
- **Drop-in replacement**: Single function call converts v1 backend to v2 server options
- **Full mailbox operations**: SELECT, CREATE, DELETE, RENAME, SUBSCRIBE/UNSUBSCRIBE, LIST, STATUS
- **Complete message handling**: FETCH, STORE, SEARCH, COPY, APPEND, EXPUNGE
- **Update notifications**: Proper IDLE and Poll support with v1→v2 update bridging
- **Extension support**: Conditional MOVE and APPENDLIMIT capabilities
- **Cache-compatible**: Preserves UIDs, UIDVALIDITY, flags, and mailbox state exactly as stored by v1 backend

## Installation

```bash
go get github.com/foxcpp/go-imap-backend-adapter
```

## Usage

```go
package main

import (
    "log"
    "net"
    
    adapter "github.com/foxcpp/go-imap-backend-adapter"
    "github.com/emersion/go-imap/v2/imapserver"
    
    // Your v1 backend - e.g., maildir
    "github.com/foxcpp/go-imap-maildir"
)
This library provides an adapter that wraps a **v1 forked `backend.Backend`** (from `github.com/foxcpp/go-imap`, the foxcpp fork) and exposes it as a **v2 `imapserver.Session`** (from `github.com/emersion/go-imap/v2`), enabling v1 backend implementations to work with the v2 IMAP server.

**IMPORTANT**: This adapter is designed for the **foxcpp fork** of go-imap v1, which has an extended `backend.Backend` interface. It will **NOT** work with backends designed for the standard/upstream go-imap v1 (`github.com/emersion/go-imap` without the foxcpp fork).
func main() {
    // Create your v1 backend
    v1Backend := maildir.NewBackend("/path/to/maildir")
    
    // Wrap it for v2 server
    options := adapter.WrapBackend(v1Backend)
    
    // Optionally customize server options
    options.InsecureAuth = false // Require TLS for authentication
    // options.TLSConfig = &tls.Config{...}
    // options.Logger = slog.New(...)
    
    // Create v2 IMAP server
    server := imapserver.New(options)
    
    // Start listening
    listener, err := net.Listen("tcp", ":143")
    if err != nil {
        log.Fatal(err)
    }
    
    log.Println("IMAP server listening on :143")
    if err := server.Serve(listener); err != nil {
        log.Fatal(err)
    }
}
```

## Advanced Configuration

### Enabling/Disabling MOVE Extension

```go
options := adapter.WrapBackendWithOptions(v1Backend, &adapter.AdapterOptions{
    EnableMove: false, // Disable MOVE even if backend supports it
})
```

### Backend Capabilities

## Requirements
The adapter automatically detects and enables capabilities based on your v1 backend's interface implementations:
Your v1 backend **must** be compatible with the foxcpp fork of go-imap v1:

- Use `github.com/foxcpp/go-imap` (or the replace directive to `github.com/emersion/go-imap`)
- NOT the standard `github.com/emersion/go-imap` v1 

Compatible backends include:
- `github.com/foxcpp/go-imap-maildir`
- `github.com/foxcpp/go-imap-sql`
- Any backend implementing the extended `backend.Backend` interface from the foxcpp fork


- **MOVE**: Advertised if backend's mailboxes implement `backend.MoveMailbox`
- **APPENDLIMIT**: Advertised if backend implements `backend.AppendLimitBackend`
- **IDLE**: Always available if v1 backend supports it
- **IMAP4rev1**: Always enabled

Capabilities **NOT** supported (v1 limitations):
- **UIDPLUS**: v1 `CreateMessage` and `CopyMessages` don't return UIDs
- **IMAP4rev2**: v1 interface doesn't provide sufficient support
- **ESEARCH**, **LIST-EXTENDED**, **LIST-STATUS**: v1 API too simple

## Implementation Details

### Type Conversions

The adapter performs comprehensive type conversions between v1 and v2:

- **Flags**: `[]string` ↔ `[]imap.Flag`
- **Envelope**: Full structure mapping with address parsing
- **BodyStructure**: Recursive conversion of MIME structure
- **SearchCriteria**: Complete criteria translation
- **NumSet**: `imap.SeqSet`/`imap.UIDSet` conversion

### Update Delivery

The adapter implements a thread-safe update bridge (`backend.Conn`) that translates v1 unilateral updates to v2 responses:

- `*backend.ExpungeUpdate` → `UpdateWriter.WriteExpunge()`
- `*backend.MessageUpdate` → `UpdateWriter.WriteMessageFlags()`
- `*backend.MailboxUpdate` → `UpdateWriter.WriteNumMessages()` + `WriteNumRecent()`

### Literal Size Handling

For messages >2GB, literal sizes are truncated from `int64` (v2) to `int` (v1) due to v1 API limitations. This is unlikely to affect real-world usage.

## Supported Backends

Tested with:
- **go-imap-maildir** (filesystem-backed): Fully functional
- **go-imap-sql** (database-backed): Fully functional
- **go-imap memory backend**: Basic operations work

## Limitations

1. **UIDPLUS not supported**: APPEND and COPY don't return UIDs (v1 limitation)
2. **No UID EXPUNGE**: Requires UIDPLUS which isn't supported
3. **\Recent flag**: May not be accurate if v1 backend doesn't track it properly
4. **Non-atomic STORE responses**: Non-silent STORE does re-fetch (v1 UpdateMessagesFlags doesn't return new flags)
5. **LIST-STATUS**: Not optimized; may require multiple STATUS calls

## Testing

The library includes infrastructure for testing with ImapTest:

```bash
go test -tags imaptest -v ./tests/ \
    -test.imaptest=/path/to/imaptest \
    -test.imaptest-dir=/path/to/imaptest/src/tests/
```

See [PLAN.md](PLAN.md) for complete implementation specification and design rationale.

## License

Same as go-imap (MIT License)

## Contributing

Please open issues for bugs or feature requests. Pull requests are welcome!
