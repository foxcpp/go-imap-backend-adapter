# go-imap Backend Adapter: v1 (foxcpp fork) → v2 (upstream) Implementation Plan

## 1. Project Overview

### Goal
Implement an adapter layer that wraps a **v1 forked `backend.Backend`** (from `github.com/foxcpp/go-imap`, aliased as `github.com/emersion/go-imap`) and exposes it as a **v2 `imapserver.Session`** (from `github.com/emersion/go-imap/v2`), enabling v1 backend implementations to be used with the v2 IMAP server.

### Constraints
1. **IMAP4rev1-compatible only** — no IMAP4rev2-specific features unless trivially supportable.
2. **Drop-in replacement** — a single wrapping call converts a v1 `Backend` into v2 server `Options`.
3. **Cache/storage compatible** — UIDs, UIDVALIDITY, flags, and mailbox state must be preserved exactly as the v1 backend stores them; no re-indexing or migration.
4. **No extensions** unless they can be mapped efficiently and correctly from the v1 interface.

### Module Layout
```
github.com/foxcpp/go-imap-backend-adapter/
├── go.mod
├── adapter.go           # Public API: WrapBackend function
├── session.go           # v2 Session implementation wrapping v1 Backend+User+Mailbox
├── convert.go           # Type conversion helpers (v1 ↔ v2)
├── updates.go           # Update delivery bridge (v1 backend.Conn → v2 UpdateWriter)
├── errors.go            # Error mapping (v1 sentinel errors → v2 imap.Error)
├── PLAN.md
└── tests/
    ├── imaptest_test.go  # (existing) imaptest scripted test runner
    └── utils/
        └── server.go     # (existing) test server scaffold
```

---

## 2. Interface Mapping: v1 → v2

### 2.1 Top-Level Entry Point

**v2 requires:** `imapserver.Options.NewSession func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error)`

**v1 provides:** `backend.Backend.Login(connInfo *imap.ConnInfo, username, password string) (backend.User, error)`

The adapter's `NewSession` callback must return a **pre-login session** object. Login is handled later by `Session.Login()`. The adapter session struct needs:
- A reference to the v1 `Backend`
- A reference to the v2 `*imapserver.Conn` (to extract `net.Conn` for `ConnInfo`)
- Mutable state for the logged-in user and selected mailbox

```go
// adapter.go — public API

func WrapBackend(be backend.Backend) *imapserver.Options {
    return &imapserver.Options{
        NewSession: func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
            return &session{
                backend: be,
                conn:    conn,
            }, &imapserver.GreetingData{}, nil
        },
        Caps: imap.CapSet{
            imap.CapIMAP4rev1: {},
            // Additional caps conditionally, see §2.12
        },
        InsecureAuth: true, // Delegate TLS policy to caller
    }
}
```

The caller can override `TLSConfig`, `InsecureAuth`, `Logger`, and `DebugWriter` on the returned `Options` before passing them to `imapserver.New()`.

### 2.2 Session Struct

```go
// session.go

type session struct {
    backend  backend.Backend
    conn     *imapserver.Conn

    user     backend.User    // nil until Login succeeds
    mailbox  backend.Mailbox // nil until Select succeeds
    mboxName string          // selected mailbox name
    readOnly bool            // EXAMINE vs SELECT

    // Bridge for delivering v1 updates into v2 writers
    updateBridge *updateBridge
}
```

This struct implements `imapserver.Session`. It conditionally implements `imapserver.SessionMove` and `imapserver.SessionAppendLimit` (see §2.10, §2.12).

### 2.3 Session.Login

```
v2: Login(username, password string) error
v1: Backend.Login(connInfo *imap.ConnInfo, username, password string) (User, error)
```

**Mapping:**

1. Build a `*imap.ConnInfo` from `s.conn.NetConn()`:
   - `RemoteAddr` = `netConn.RemoteAddr()`
   - `LocalAddr` = `netConn.LocalAddr()`
   - `TLS`: attempt `netConn.(*tls.Conn).ConnectionState()` — if the connection isn't TLS, set to `nil`.
2. Call `s.backend.Login(connInfo, username, password)`.
3. If error matches `backend.ErrInvalidCredentials`, return `imapserver.ErrAuthFailed`.
4. Otherwise store the resulting `User` in `s.user`.

### 2.4 Session.Select

```
v2: Select(mailbox string, options *imap.SelectOptions) (*imap.SelectData, error)
v1: User.GetMailbox(name string, readOnly bool, conn backend.Conn) (*imap.MailboxStatus, Mailbox, error)
```

**Mapping:**

1. If a mailbox is already selected (`s.mailbox != nil`), close it first via `s.mailbox.Close()`.
2. Create an `updateBridge` that implements `backend.Conn` (see §2.9). Store it.
3. Call `s.user.GetMailbox(mailbox, options.ReadOnly, s.updateBridge)`.
4. Convert the returned v1 `*imap.MailboxStatus` to v2 `*imap.SelectData`:

   | v2 `SelectData` field | v1 `MailboxStatus` field | Notes |
   |---|---|---|
   | `Flags` | `Flags` | Convert `[]string` → `[]imap.Flag` |
   | `PermanentFlags` | `PermanentFlags` | Convert `[]string` → `[]imap.Flag` |
   | `NumMessages` | `Messages` | Direct uint32 copy |
   | `NumRecent` | `Recent` | Direct uint32 copy |
   | `FirstUnseenSeqNum` | `UnseenSeqNum` | Direct uint32 copy |
   | `UIDNext` | `UidNext` | Convert `uint32` → `imap.UID` |
   | `UIDValidity` | `UidValidity` | Direct uint32 copy |

5. Store `s.mailbox`, `s.mboxName`, `s.readOnly`.

### 2.5 Session.List

```
v2: List(w *imapserver.ListWriter, ref string, patterns []string, options *imap.ListOptions) error
v1: User.ListMailboxes(subscribed bool) ([]imap.MailboxInfo, error)
```

**Mapping:**

This is a **lossy mapping** — v1 only supports basic LIST and LSUB (subscribed=true). The adapter must handle:

1. **Empty patterns (hierarchy delimiter request):** Return a single `ListData` with an empty mailbox name and the delimiter. v1 `MailboxInfo.Delimiter` is a string but is always a single char. Return its first rune.

2. **Regular patterns:** Call `s.user.ListMailboxes(options.SelectSubscribed)` to get `[]imap.MailboxInfo`. For each returned `MailboxInfo`:
   - Use `imapserver.MatchList(info.Name, rune(info.Delimiter[0]), ref, pattern)` to filter.
   - Convert to `imap.ListData`:
     - `Mailbox` = `info.Name`
     - `Delim` = `rune(info.Delimiter[0])` (or 0 if empty)
     - `Attrs` = Convert `info.Attributes` (`[]string` → `[]imap.MailboxAttr`)
   - Call `w.WriteList(&listData)`.

3. **LIST-STATUS (options.ReturnStatus):** If `options.ReturnStatus != nil`, after constructing each `ListData`, also call `s.user.Status(info.Name, convertStatusOptions(options.ReturnStatus))` and set `listData.Status`. This is a performance **optimization** — if it's too complex, skip it and let the server issue separate STATUS commands.

4. **Ignore unsupported options:** `SelectRemote`, `SelectRecursiveMatch`, `SelectSpecialUse`, `ReturnChildren`, `ReturnSpecialUse` — these require backend support v1 doesn't have. Return clean data for what's available.

### 2.6 Session.Status

```
v2: Status(mailbox string, options *imap.StatusOptions) (*imap.StatusData, error)
v1: User.Status(mbox string, items []imap.StatusItem) (*imap.MailboxStatus, error)
```

**Mapping:**

1. Convert `*imap.StatusOptions` (v2) → `[]imap.StatusItem` (v1):

   | v2 StatusOptions field | v1 StatusItem |
   |---|---|
   | `NumMessages` | `StatusMessages` |
   | `NumRecent` | `StatusRecent` |
   | `UIDNext` | `StatusUidNext` |
   | `UIDValidity` | `StatusUidValidity` |
   | `NumUnseen` | `StatusUnseen` |
   | `AppendLimit` | `StatusAppendLimit` |
   | `NumDeleted` | *(not available in v1, skip)* |
   | `Size` | *(not available in v1, skip)* |

2. Call `s.user.Status(mailbox, items)`.

3. Convert the returned v1 `*imap.MailboxStatus` → v2 `*imap.StatusData`:

   | v2 StatusData field | v1 MailboxStatus field | Notes |
   |---|---|---|
   | `Mailbox` | `Name` | string copy |
   | `NumMessages` | `Messages` | `*uint32` — allocate if requested |
   | `NumRecent` | `Recent` | `*uint32` — allocate if requested |
   | `UIDNext` | `UidNext` | `imap.UID(val)` |
   | `UIDValidity` | `UidValidity` | direct |
   | `NumUnseen` | `Unseen` | `*uint32` — allocate if requested |
   | `AppendLimit` | `AppendLimit` | `*uint32` — allocate if requested and non-zero |
   
   Fields not supported in v1 (`NumDeleted`, `Size`, etc.) are left as zero/nil.

### 2.7 Session.Append

```
v2: Append(mailbox string, r imap.LiteralReader, options *imap.AppendOptions) (*imap.AppendData, error)
v1: User.CreateMessage(mbox string, flags []string, date time.Time, body imap.Literal, selectedMailbox Mailbox) error
```

**Mapping:**

1. Convert `options.Flags` (`[]imap.Flag` → `[]string`).
2. Wrap `imap.LiteralReader` (v2) as `imap.Literal` (v1). v2's `LiteralReader` has `Size() int64`, v1's `Literal` has `Len() int`. Create a simple wrapper:
   ```go
   type literalWrapper struct {
       imap.LiteralReader
   }
   func (w *literalWrapper) Len() int {
       return int(w.Size())
   }
   ```
3. Call `s.user.CreateMessage(mailbox, flags, options.Time, wrappedLiteral, s.mailbox)`.
   - `s.mailbox` may be `nil` if no mailbox is selected — that's fine, v1 expects `nil` in that case.
4. v1 `CreateMessage` returns only `error`. v2 expects `*imap.AppendData` containing `UID` and `UIDValidity`. Since v1 doesn't return these, return `&imap.AppendData{}` (empty/zero value). This means **UIDPLUS/APPENDUID won't be advertised** — it relies on the v1 backend not supporting it.

**Important:** Do NOT advertise `UIDPLUS` capability since `CreateMessage` cannot return the UID of the appended message.

### 2.8 Session.Fetch

```
v2: Fetch(w *FetchWriter, numSet imap.NumSet, options *imap.FetchOptions) error
v1: Mailbox.ListMessages(uid bool, seqset *imap.SeqSet, items []imap.FetchItem, ch chan<- *imap.Message) error
```

This is the **most complex mapping** in the adapter.

**Step 1: Convert NumSet → v1 SeqSet + uid bool**

```go
uid, seqset := convertNumSet(numSet)
```

- If `numSet` is `imap.UIDSet`, set `uid = true` and convert each `UIDRange` to `imap.Seq{Start: uint32(r.Start), Stop: uint32(r.Stop)}`, building a v1 `*imap.SeqSet`.
- If `numSet` is `imap.SeqSet`, set `uid = false` and convert each `SeqRange` to `imap.Seq{Start: r.Start, Stop: r.Stop}`.

**Step 2: Convert FetchOptions → []FetchItem**

Build `[]imap.FetchItem` from `*imap.FetchOptions`:

| v2 FetchOptions field | v1 FetchItem | Notes |
|---|---|---|
| `UID` | `FetchUid` | Always include UID for correct mapping |
| `Flags` | `FetchFlags` | |
| `InternalDate` | `FetchInternalDate` | |
| `RFC822Size` | `FetchRFC822Size` | |
| `Envelope` | `FetchEnvelope` | |
| `BodyStructure.Extended=false` | `FetchBody` | |
| `BodyStructure.Extended=true` | `FetchBodyStructure` | |
| `BodySection[i]` | `FetchItem("BODY[...]")` or `FetchItem("BODY.PEEK[...]")` | Reconstruct the BODY[section]<partial> string; use PEEK variant if `Peek=true` |

Always include `FetchUid` in the items list even if not explicitly requested — it's needed to properly map messages to the v2 writer.

**Step 3: Receive messages and write to FetchWriter**

```go
ch := make(chan *imap.Message, 10)
done := make(chan error, 1)
go func() {
    done <- s.mailbox.ListMessages(uid, seqset, items, ch)
}()

for msg := range ch {
    respWriter := w.CreateMessage(msg.SeqNum)
    writeV1MessageToV2(respWriter, msg, options)
    if err := respWriter.Close(); err != nil {
        return err
    }
}
return <-done
```

**Step 4: `writeV1MessageToV2` implementation**

For each populated field in the v1 `*imap.Message`:

- **UID:** `respWriter.WriteUID(imap.UID(msg.Uid))`
- **Flags:** `respWriter.WriteFlags(convertFlagsToV2(msg.Flags))`
- **InternalDate:** `respWriter.WriteInternalDate(msg.InternalDate)`
- **RFC822.SIZE:** `respWriter.WriteRFC822Size(int64(msg.Size))`
- **Envelope:** Convert v1 `*imap.Envelope` → v2 `*imap.Envelope` (see §3.1)
- **BodyStructure/Body:** Convert v1 `*imap.BodyStructure` → v2 `imap.BodyStructure` (see §3.2)
- **Body sections:** For each `(sectionName, literal)` in `msg.Body`:
  - Convert v1 `*BodySectionName` → v2 `*FetchItemBodySection`
  - Read all bytes from the v1 `Literal`
  - Write via `respWriter.WriteBodySection(section, int64(len(buf)))` + `Write` + `Close`

### 2.9 Session.Store

```
v2: Store(w *FetchWriter, numSet imap.NumSet, flags *imap.StoreFlags, options *imap.StoreOptions) error
v1: Mailbox.UpdateMessagesFlags(uid bool, seqset *imap.SeqSet, operation imap.FlagsOp, silent bool, flags []string) error
```

**Mapping:**

1. Convert `numSet` → `(uid bool, seqset *imap.SeqSet)` (same as Fetch).
2. Convert `flags.Op` (`imap.StoreFlagsOp`) → v1 `imap.FlagsOp`:

   | v2 | v1 |
   |---|---|
   | `StoreFlagsSet` | `SetFlags` |
   | `StoreFlagsAdd` | `AddFlags` |
   | `StoreFlagsDel` | `RemoveFlags` |

3. Convert `flags.Flags` (`[]imap.Flag` → `[]string`).
4. Call `s.mailbox.UpdateMessagesFlags(uid, seqset, op, flags.Silent, flagStrings)`.
5. If `!flags.Silent`, need to return updated flags. After `UpdateMessagesFlags` returns, call `Fetch` with only `FetchFlags:true, UID:true` to get the new flag state and write it to the `FetchWriter`.

**Important caveat:** v1's `UpdateMessagesFlags` does NOT return updated flags. For non-silent STORE, the adapter must re-fetch. This is a correctness concern for atomicity, but acceptable for IMAP4rev1 compliance.

### 2.10 Session.Copy

```
v2: Copy(numSet imap.NumSet, dest string) (*imap.CopyData, error)
v1: Mailbox.CopyMessages(uid bool, seqset *imap.SeqSet, dest string) error
```

**Mapping:**

1. Convert `numSet`.
2. Call `s.mailbox.CopyMessages(uid, seqset, dest)`.
3. v1 returns only `error`. Since v1 cannot return UID mapping, return `&imap.CopyData{}`.
4. Do NOT advertise `UIDPLUS` — `COPYUID` response codes won't be available.

### 2.11 Session.Search

```
v2: Search(kind NumKind, criteria *imap.SearchCriteria, options *imap.SearchOptions) (*imap.SearchData, error)
v1: Mailbox.SearchMessages(uid bool, criteria *imap.SearchCriteria) ([]uint32, error)
```

**Mapping:**

1. Convert `kind` to `uid bool`: `NumKindUID → true`, `NumKindSeq → false`.
2. Convert v2 `*imap.SearchCriteria` → v1 `*imap.SearchCriteria` (see §3.3).
3. Call `s.mailbox.SearchMessages(uid, v1Criteria)`.
4. Convert `[]uint32` → `*imap.SearchData`:
   ```go
   data := &imap.SearchData{Count: uint32(len(results))}
   if uid {
       var uidSet imap.UIDSet
       for _, n := range results {
           uidSet.AddNum(imap.UID(n))
           // track min/max
       }
       data.All = uidSet
   } else {
       var seqSet imap.SeqSet
       for _, n := range results {
           seqSet.AddNum(n)
       }
       data.All = seqSet
   }
   // Set data.Min, data.Max from results
   ```
5. Ignore `options` (ESEARCH-specific features like `ReturnMin`/`ReturnMax`/`ReturnSave`). The v2 server will handle ESEARCH response formatting if enabled, but the adapter provides the full result set. The server code will use `data.Min`, `data.Max`, `data.Count` if populated.

### 2.12 Session.Expunge

```
v2: Expunge(w *ExpungeWriter, uids *imap.UIDSet) error
v1: Mailbox.Expunge() error
```

**Mapping:**

1. If `uids != nil`, this is a UID EXPUNGE (requires UIDPLUS). Since v1's `Expunge()` has no UID filter, and we do NOT advertise UIDPLUS, this case should not occur. If it does, return an appropriate error.
2. Call `s.mailbox.Expunge()`.
3. The v1 `Expunge()` method doesn't return the list of expunged sequence numbers directly — expunge notifications are delivered via the update mechanism (see §2.13). The v2 `ExpungeWriter` is used by `Poll`/`Idle` to deliver expunge notifications.

**Note:** The v2 `Expunge` method's `ExpungeWriter` is for immediate expunge responses. Since v1 delivers expunge notifications through the update channel (see §2.13), the adapter should:
- Call `s.mailbox.Expunge()`.
- Then call `s.mailbox.Poll(true)` equivalent to flush pending expunge updates, converting them and writing to `ExpungeWriter`.

The exact implementation depends on how the v1 backend delivers its updates (see §2.13).

### 2.13 Session.Poll and Session.Idle

```
v2: Poll(w *UpdateWriter, allowExpunge bool) error
v2: Idle(w *UpdateWriter, stop <-chan struct{}) error
v1: Mailbox.Poll(expunge bool) error
v1: Mailbox.Idle(done <-chan struct{})
```

**Mapping for Poll:**

1. If `s.mailbox == nil`, return nil (no mailbox selected).
2. Set the current `UpdateWriter` on the `updateBridge` so it can deliver queued updates.
3. Call `s.mailbox.Poll(allowExpunge)`.
4. The v1 `Poll` triggers the backend to call `backend.Conn.SendUpdate(upd)` for any pending changes. The `updateBridge` (§2.14) receives these and writes them to the v2 `UpdateWriter`.
5. Clear the `UpdateWriter` from the bridge after `Poll` returns.

**Mapping for Idle:**

1. If `s.mailbox == nil`, block on stop channel and return nil.
2. Set the `UpdateWriter` on the `updateBridge`.
3. Call `s.mailbox.Idle(stop)` — this blocks until `stop` is signaled.
4. Clear the `UpdateWriter` from the bridge.

### 2.14 Update Bridge (v1 backend.Conn → v2 UpdateWriter)

The v1 forked backend uses `backend.Conn.SendUpdate(upd backend.Update)` to deliver unilateral updates. The v2 server uses `UpdateWriter` methods.

```go
// updates.go

type updateBridge struct {
    mu     sync.Mutex
    writer *imapserver.UpdateWriter
}

// Implements backend.Conn
func (b *updateBridge) SendUpdate(upd backend.Update) error {
    b.mu.Lock()
    w := b.writer
    b.mu.Unlock()

    if w == nil {
        // No active writer; queue or discard
        // v1 backends may call SendUpdate at any time, so we must handle this
        return nil
    }

    switch u := upd.(type) {
    case *backend.ExpungeUpdate:
        return w.WriteExpunge(u.SeqNum)
    case *backend.MessageUpdate:
        return w.WriteMessageFlags(u.SeqNum, imap.UID(u.Uid), convertFlagsToV2(u.Flags))
    case *backend.MailboxUpdate:
        if err := w.WriteNumMessages(u.Messages); err != nil {
            return err
        }
        return w.WriteNumRecent(u.Recent)
    case *backend.StatusUpdate:
        // v2 doesn't have a direct equivalent; ignore or log
        return nil
    case *backend.MailboxInfoUpdate:
        // v2 doesn't have direct equivalent in update path; ignore
        return nil
    default:
        return nil
    }
}

func (b *updateBridge) setWriter(w *imapserver.UpdateWriter) {
    b.mu.Lock()
    b.writer = w
    b.mu.Unlock()
}
```

**Critical design decision:** v1 backends may call `SendUpdate` from any goroutine at any time. The update bridge must be goroutine-safe. When no `UpdateWriter` is set (between commands), updates from the v1 backend will be **silently dropped**. This is acceptable because:
- v2's `Poll` is called before every command response, at which point the writer is set.
- v1 backends that call `SendUpdate` outside of `Poll`/`Idle` expect the server to buffer updates anyway.

If update loss is a concern, add a bounded queue of pending updates in the bridge, flushed when `setWriter` is called.

### 2.15 Session.Unselect

```
v2: Unselect() error
v1: Mailbox.Close() error
```

Direct mapping. After calling `s.mailbox.Close()`, set `s.mailbox = nil`, `s.mboxName = ""`.

### 2.16 Session.Close

```
v2: Close() error
v1: User.Logout() error
```

1. If `s.mailbox != nil`, call `s.mailbox.Close()`.
2. If `s.user != nil`, call `s.user.Logout()`.

### 2.17 Session.Create / Session.Delete / Session.Rename

```
v2: Create(mailbox string, options *imap.CreateOptions) error
v1: User.CreateMailbox(name string) error

v2: Delete(mailbox string) error
v1: User.DeleteMailbox(name string) error

v2: Rename(mailbox, newName string, options *imap.RenameOptions) error
v1: User.RenameMailbox(existingName, newName string) error
```

Direct mappings. `CreateOptions` and `RenameOptions` are ignored (v1 doesn't support them).

### 2.18 Session.Subscribe / Session.Unsubscribe

```
v2: Subscribe(mailbox string) error  /  Unsubscribe(mailbox string) error
v1: User.SetSubscribed(mbox string, subscribed bool) error
```

- `Subscribe(name)` → `s.user.SetSubscribed(name, true)`
- `Unsubscribe(name)` → `s.user.SetSubscribed(name, false)`

---

## 3. Type Conversion Details

### 3.1 Envelope (v1 → v2)

v1 `*imap.Envelope` → v2 `*imap.Envelope`:

The v1 and v2 `Envelope` structs are structurally similar but live in different packages with different `Address` types.

```go
func convertEnvelope(v1env *imapv1.Envelope) *imap.Envelope {
    if v1env == nil { return nil }
    return &imap.Envelope{
        Date:      v1env.Date,
        Subject:   v1env.Subject,
        From:      convertAddresses(v1env.From),
        Sender:    convertAddresses(v1env.Sender),
        ReplyTo:   convertAddresses(v1env.ReplyTo),
        To:        convertAddresses(v1env.To),
        Cc:        convertAddresses(v1env.Cc),
        Bcc:       convertAddresses(v1env.Bcc),
        InReplyTo: parseMsgIdList(v1env.InReplyTo), // v1 has string, v2 has []string
        MessageID: parseMsgId(v1env.MessageId),      // v1 has string, v2 has string (no angle brackets)
    }
}
```

For addresses: v1 `*imap.Address` has `PersonalName`, `AtDomainList`, `MailboxName`, `HostName`. v2 `imap.Address` has `Name`, `Mailbox`, `Host`.

```go
func convertAddress(a *imapv1.Address) imap.Address {
    return imap.Address{
        Name:    a.PersonalName,
        Mailbox: a.MailboxName,
        Host:    a.HostName,
    }
}
```

**Note on InReplyTo:** v1 stores `InReplyTo` as a single string (raw header value). v2 expects `[]string` with individual message IDs, angle brackets stripped. Parse using standard message-id extraction.

### 3.2 BodyStructure (v1 → v2)

v1 `*imap.BodyStructure` → v2 `imap.BodyStructure` (interface: `*imap.BodyStructureSinglePart` or `*imap.BodyStructureMultiPart`):

v1 uses a single `BodyStructure` struct with a `Parts` field:
- If `Parts` is non-empty → multipart → return `*imap.BodyStructureMultiPart`
- Otherwise → single part → return `*imap.BodyStructureSinglePart`

```go
func convertBodyStructure(v1bs *imapv1.BodyStructure) imap.BodyStructure {
    if len(v1bs.Parts) > 0 {
        // Multipart
        mp := &imap.BodyStructureMultiPart{
            Subtype: v1bs.MIMESubType,
        }
        for _, part := range v1bs.Parts {
            mp.Children = append(mp.Children, convertBodyStructure(part))
        }
        if v1bs.Extended {
            mp.Extended = &imap.BodyStructureMultiPartExt{
                Params: v1bs.Params,
                Disposition: convertDisposition(v1bs),
                Language:    v1bs.Language,
                Location:    v1bs.Location,
            }
        }
        return mp
    }

    sp := &imap.BodyStructureSinglePart{
        Type:        v1bs.MIMEType,
        Subtype:     v1bs.MIMESubType,
        Params:      v1bs.Params,
        ID:          v1bs.Id,
        Description: v1bs.Description,
        Encoding:    v1bs.Encoding,
        Size:        v1bs.Size,
    }
    if strings.EqualFold(v1bs.MIMEType, "text") {
        sp.Text = &imap.BodyStructureText{NumLines: int64(v1bs.Lines)}
    }
    if strings.EqualFold(v1bs.MIMEType, "message") && strings.EqualFold(v1bs.MIMESubType, "rfc822") {
        sp.MessageRFC822 = &imap.BodyStructureMessageRFC822{
            Envelope:      convertEnvelope(v1bs.Envelope),
            BodyStructure: convertBodyStructure(v1bs.BodyStructure),
            NumLines:      int64(v1bs.Lines),
        }
    }
    if v1bs.Extended {
        sp.Extended = &imap.BodyStructureSinglePartExt{
            Disposition: convertDisposition(v1bs),
            Language:    v1bs.Language,
            Location:    v1bs.Location,
        }
    }
    return sp
}
```

### 3.3 SearchCriteria (v2 → v1)

v2 `*imap.SearchCriteria` → v1 `*imap.SearchCriteria`:

| v2 field | v1 field | Notes |
|---|---|---|
| `SeqNum []SeqSet` | `SeqNum *SeqSet` | Take first, OR with AND; if multiple, nest in AND via `Not` |
| `UID []UIDSet` | `Uid *SeqSet` | Convert `UIDSet` → v1 `SeqSet` (same wire format, different types) |
| `Since` | `Since` | Direct |
| `Before` | `Before` | Direct |
| `SentSince` | `SentSince` | Direct |
| `SentBefore` | `SentBefore` | Direct |
| `Header []SearchCriteriaHeaderField` | `Header textproto.MIMEHeader` | Convert key-value pairs to MIMEHeader |
| `Body []string` | `Body []string` | Direct |
| `Text []string` | `Text []string` | Direct |
| `Flag []Flag` | `WithFlags []string` | Convert Flag → string |
| `NotFlag []Flag` | `WithoutFlags []string` | Convert Flag → string |
| `Larger int64` | `Larger uint32` | Truncate (v1 is uint32) |
| `Smaller int64` | `Smaller uint32` | Truncate |
| `Not []SearchCriteria` | `Not []*SearchCriteria` | Recursive, convert to pointers |
| `Or [][2]SearchCriteria` | `Or [][2]*SearchCriteria` | Recursive, convert to pointers |

**Multiple SeqNum/UID conversion:** v2 allows multiple SeqSets (intersected). v1 allows only one SeqSet. If v2 has multiple, intersect them or use `Not`/`Or` to compose. Simplest approach: iterate v2 `SeqNum` entries and compose into one by intersecting the ranges. For robustness, if >1, build nested AND criteria.

### 3.4 NumSet Conversion (v2 → v1)

```go
func convertNumSet(numSet imap.NumSet) (uid bool, seqset *imapv1.SeqSet) {
    seqset = new(imapv1.SeqSet)
    switch ns := numSet.(type) {
    case imap.SeqSet:
        uid = false
        for _, r := range ns {
            seqset.Set = append(seqset.Set, imapv1.Seq{Start: r.Start, Stop: r.Stop})
        }
    case imap.UIDSet:
        uid = true
        for _, r := range ns {
            seqset.Set = append(seqset.Set, imapv1.Seq{Start: uint32(r.Start), Stop: uint32(r.Stop)})
        }
    }
    return
}
```

### 3.5 Flag Conversion

```go
func convertFlagsToV2(v1flags []string) []imap.Flag {
    flags := make([]imap.Flag, len(v1flags))
    for i, f := range v1flags {
        flags[i] = imap.Flag(f)
    }
    return flags
}

func convertFlagsToV1(v2flags []imap.Flag) []string {
    flags := make([]string, len(v2flags))
    for i, f := range v2flags {
        flags[i] = string(f)
    }
    return flags
}
```

### 3.6 FetchItem String Construction (v2 FetchItemBodySection → v1 FetchItem string)

v1 uses string-based fetch items like `BODY[HEADER]`, `BODY.PEEK[1.2.MIME]`, `BODY[]<0.100>`.

```go
func bodySectionToFetchItem(section *imap.FetchItemBodySection) imap.FetchItem {
    var sb strings.Builder
    if section.Peek {
        sb.WriteString("BODY.PEEK[")
    } else {
        sb.WriteString("BODY[")
    }
    // Part numbers: "1.2.3"
    for i, p := range section.Part {
        if i > 0 { sb.WriteByte('.') }
        fmt.Fprintf(&sb, "%d", p)
    }
    // Specifier
    if len(section.Part) > 0 && section.Specifier != "" {
        sb.WriteByte('.')
    }
    sb.WriteString(string(section.Specifier))
    // Header fields
    if len(section.HeaderFields) > 0 {
        sb.WriteString(".FIELDS (")
        sb.WriteString(strings.Join(section.HeaderFields, " "))
        sb.WriteString(")")
    } else if len(section.HeaderFieldsNot) > 0 {
        sb.WriteString(".FIELDS.NOT (")
        sb.WriteString(strings.Join(section.HeaderFieldsNot, " "))
        sb.WriteString(")")
    }
    sb.WriteByte(']')
    // Partial
    if section.Partial != nil {
        fmt.Fprintf(&sb, "<%d.%d>", section.Partial.Offset, section.Partial.Size)
    }
    return imap.FetchItem(sb.String())
}
```

### 3.7 v1 BodySectionName → v2 FetchItemBodySection

Reverse of §3.6. Parse the v1 `*imap.BodySectionName` struct:

```go
func convertBodySectionName(v1sec *imapv1.BodySectionName) *imap.FetchItemBodySection {
    section := &imap.FetchItemBodySection{
        Specifier:       imap.PartSpecifier(v1sec.BodySectionName.Specifier),
        Part:            v1sec.BodySectionName.Path,   // []int
        Peek:            v1sec.Peek,
        HeaderFields:    v1sec.BodySectionName.Fields,
        HeaderFieldsNot: v1sec.BodySectionName.NotFields,
    }
    if v1sec.Partial != nil {
        section.Partial = &imap.SectionPartial{
            Offset: int64(v1sec.Partial.Offset),
            Size:   int64(v1sec.Partial.Length),
        }
    }
    return section
}
```

**Note:** Verify the exact v1 `BodySectionName` struct fields. The forked v1 `BodySectionName` has: `Specifier` (string: "HEADER", "TEXT", "MIME", "HEADER.FIELDS", "HEADER.FIELDS.NOT"), `Path` ([]int), `Fields` ([]string, for HEADER.FIELDS), `NotFields` ([]string, for HEADER.FIELDS.NOT), `Peek` (bool), `Partial` (*SectionPartial with Offset, Length uint32). These need exact field name verification during implementation.

### 3.8 Error Conversion

```go
func convertError(err error) error {
    if err == nil {
        return nil
    }
    switch {
    case err == backend.ErrInvalidCredentials:
        return imapserver.ErrAuthFailed
    case err == backend.ErrNoSuchMailbox:
        return &imap.Error{
            Type: imap.StatusResponseTypeNo,
            Code: imap.ResponseCodeNonExistent,
            Text: "No such mailbox",
        }
    case err == backend.ErrMailboxAlreadyExists:
        return &imap.Error{
            Type: imap.StatusResponseTypeNo,
            Code: imap.ResponseCodeAlreadyExists,
            Text: "Mailbox already exists",
        }
    case err == backend.ErrTooBig:
        return &imap.Error{
            Type: imap.StatusResponseTypeNo,
            Code: imap.ResponseCodeTooBig,
            Text: "Message too large",
        }
    default:
        // Wrap generic errors as NO responses
        return &imap.Error{
            Type: imap.StatusResponseTypeNo,
            Text: err.Error(),
        }
    }
}
```

---

## 4. Capabilities Strategy

### Capabilities to Advertise

| Capability | Advertise? | Rationale |
|---|---|---|
| `IMAP4rev1` | **Yes** | Primary goal |
| `IMAP4rev2` | **No** | Not enough v1 support |
| `UIDPLUS` | **No** | v1 `CreateMessage`/`CopyMessages` don't return UIDs |
| `MOVE` | **Conditional** | Only if v1 mailbox implements `backend.MoveMailbox` |
| `NAMESPACE` | **No** | v1 backend interface doesn't expose namespace info |
| `LIST-EXTENDED` | **No** | v1 `ListMailboxes` is too simple |
| `LIST-STATUS` | **No** | Would require iterating all mailboxes for Status; inefficient |
| `ESEARCH` | **No** | v1 returns `[]uint32`, can populate `SearchData` though. Consider as low-risk enhancement. |
| `IDLE` | **Yes** | v1 `Mailbox.Idle()` directly maps |
| `APPENDLIMIT` | **Conditional** | Only if v1 backend implements `AppendLimitBackend` or `AppendLimitUser` |
| `CHILDREN` | **No** | v1 doesn't track this |
| `STATUS=SIZE` | **No** | v1 doesn't support SIZE status item |
| `UNSELECT` | **Yes** | Handled by v2 server automatically for IMAP4rev1 |
| `ENABLE` | **Yes** | Handled by v2 server automatically |
| `SASL-IR` | **Yes** | Handled by v2 server automatically |
| `LITERAL-` | **Yes** | Handled by v2 server automatically |

### SessionMove Conditional Implementation

Check at adapter creation time whether the v1 backend's mailboxes support `backend.MoveMailbox`. Since this is a per-mailbox interface, the adapter session should implement `imapserver.SessionMove` and check at runtime:

```go
func (s *session) Move(w *imapserver.MoveWriter, numSet imap.NumSet, dest string) error {
    moveMbox, ok := s.mailbox.(backend.MoveMailbox)
    if !ok {
        return &imap.Error{
            Type: imap.StatusResponseTypeNo,
            Text: "MOVE not supported",
        }
    }
    uid, seqset := convertNumSet(numSet)
    return convertError(moveMbox.MoveMessages(uid, seqset, dest))
}
```

However, the MOVE capability should only be advertised if the backend supports it. Since we don't know until a mailbox is selected, there are two approaches:

**Approach A (Recommended):** Always implement `SessionMove`. If the mailbox doesn't support it, return an error. Advertise `MOVE` in Caps. The v1 backend's `MoveMailbox` support is very common (go-imap-sql, go-imap-maildir both support it). If a specific backend doesn't support it, the error response is acceptable.

**Approach B:** Accept a configuration option at `WrapBackend` time:
```go
type AdapterOptions struct {
    EnableMove bool
}
```

### SessionAppendLimit Implementation

If the v1 backend implements `backend.AppendLimitBackend`:
```go
func (s *session) AppendLimit() uint32 {
    if alb, ok := s.backend.(backend.AppendLimitBackend); ok {
        if limit := alb.CreateMessageLimit(); limit != nil {
            return *limit
        }
    }
    return 0
}
```

The adapter session should conditionally implement `imapserver.SessionAppendLimit`. Since Go doesn't support conditional interface implementation on a single type, use a **wrapper approach**:

```go
func WrapBackend(be backend.Backend) *imapserver.Options {
    opts := &imapserver.Options{...}
    // Set Caps based on backend capabilities
    if _, ok := be.(backend.AppendLimitBackend); ok {
        // AppendLimit is handled per-session via SessionAppendLimit interface
    }
    return opts
}
```

Actually, `SessionAppendLimit` is checked per-session by the v2 server. The simplest approach: **always embed the `AppendLimit()` method** but only return meaningful data if the backend supports it. The v2 server checks `if appendLimitSession, ok := c.session.(SessionAppendLimit); ok` — so the session type must implement it or not.

Solution: Use type assertion wrapper at session creation time — create two session types or use a wrapper struct. Simplest: always implement `SessionAppendLimit` and return 0 (no limit) when the backend doesn't support it. The v2 server only calls `AppendLimit()` when the interface is satisfied, so NOT implementing it means no APPENDLIMIT announcement.

**Final approach:** Create the session struct without `SessionAppendLimit`. If the backend supports it, return a wrapping struct that also implements `SessionAppendLimit`. Use an interface embedding pattern:

```go
type sessionWithAppendLimit struct {
    *session
    limit uint32
}

func (s *sessionWithAppendLimit) AppendLimit() uint32 {
    return s.limit
}
```

---

## 5. Implementation Order

### Phase 1: Core Session (No Mailbox Operations)

**Files:** `adapter.go`, `session.go`, `errors.go`, `convert.go`

1. Define `session` struct.
2. Implement `WrapBackend()` → returns `*imapserver.Options`.
3. Implement `Session.Login()` with `ConnInfo` construction.
4. Implement `Session.Close()` → `User.Logout()`.
5. Implement error conversion utilities (`errors.go`).
6. Implement flag conversion utilities (`convert.go`).

**Verification:** Unit test that creates v2 server with a wrapped v1 memory backend and successfully authenticates.

### Phase 2: Mailbox Management

**Files:** `session.go`

1. Implement `Session.Create()`, `Session.Delete()`, `Session.Rename()`.
2. Implement `Session.Subscribe()`, `Session.Unsubscribe()`.
3. Implement `Session.List()` with proper pattern matching.
4. Implement `Session.Status()` with option conversion.

**Verification:** Unit test listing mailboxes, creating, deleting.

### Phase 3: Select and Basic Message Operations

**Files:** `session.go`, `updates.go`, `convert.go`

1. Implement `updateBridge` (`updates.go`).
2. Implement `Session.Select()` with `SelectData` conversion.
3. Implement `Session.Unselect()`.
4. Implement `Session.Append()` with literal wrapping.
5. Implement `Session.Expunge()`.
6. Implement `Session.Poll()`.
7. Implement `Session.Idle()`.

**Verification:** Create mailbox, select it, append a message, verify message count.

### Phase 4: Fetch

**Files:** `session.go`, `convert.go`

1. Implement `NumSet` conversion.
2. Implement `FetchOptions` → `[]FetchItem` conversion including body section string construction.
3. Implement `writeV1MessageToV2()` — envelope, body structure, body sections, flags, dates.
4. Implement `Session.Fetch()` with goroutine-based channel consumption.

**Verification:** Fetch messages with various items (FLAGS, ENVELOPE, BODYSTRUCTURE, BODY[]).

### Phase 5: Search, Store, Copy

**Files:** `session.go`, `convert.go`

1. Implement `SearchCriteria` conversion (v2 → v1).
2. Implement `Session.Search()` with result conversion.
3. Implement `Session.Store()` with FlagsOp conversion and non-silent re-fetch.
4. Implement `Session.Copy()`.

**Verification:** Store flags, search by flag, copy messages.

### Phase 6: Extensions (Move, AppendLimit)

**Files:** `session.go`, `adapter.go`

1. Implement `SessionMove` (conditional on `MoveMailbox`).
2. Implement `SessionAppendLimit` (conditional on `AppendLimitBackend`/`AppendLimitUser`).
3. Set capabilities in `WrapBackend` based on backend capabilities.

### Phase 7: End-to-End Testing with imaptest

**Files:** `tests/utils/server.go`, `tests/imaptest_test.go`

See §6 below.

---

## 6. Testing Strategy

### 6.1 Test Backend Selection

For imaptest testing, use **`github.com/foxcpp/go-imap-maildir`** at commit `48f0034b77b9957cd02ced293feeb9b9ac9779d4` as the primary test backend. Rationale:
- It's a real filesystem-backed backend (catches real I/O issues).
- It's a v1 backend that implements the full `backend.Backend` + `backend.User` + `backend.Mailbox` interface.
- Tests are more meaningful than an in-memory backend.

As a secondary option, use **`github.com/foxcpp/go-imap-sql`** at `946daf36ce81a5b82f8dfe814afcb57a07d0bfe7` (SQLite backend) for testing with a database-backed store.

The v1 in-memory backend (`github.com/emersion/go-imap/backend/memory`) can be used for quick smoke tests but is too simple for comprehensive testing.

### 6.2 Test Server Setup (`tests/utils/server.go`)

Complete the existing scaffold:

```go
package utils

import (
    "context"
    "net"
    "strconv"
    "testing"

    imapv2 "github.com/emersion/go-imap/v2"
    "github.com/emersion/go-imap/v2/imapserver"
    adapter "github.com/foxcpp/go-imap-backend-adapter"

    // v1 backend - e.g., maildir
    "github.com/foxcpp/go-imap-maildir"
    // or memory:
    // "github.com/emersion/go-imap/backend/memory"
)

type Server struct {
    T        *testing.T
    server   *imapserver.Server
    listener net.Listener
    dir      string // temp dir for maildir
    
    users    map[string]string // username → password
    backend  backend.Backend   // v1 backend
}

func TestServer(t *testing.T) *Server {
    dir := t.TempDir()
    
    // Create v1 backend (maildir-based)
    be := createMaildirBackend(t, dir)
    
    // Wrap with adapter
    opts := adapter.WrapBackend(be)
    opts.InsecureAuth = true
    
    srv := imapserver.New(opts)
    
    return &Server{
        T:       t,
        server:  srv,
        dir:     dir,
        users:   make(map[string]string),
        backend: be,
    }
}

func (s *Server) Account() (username, password string) {
    username = "user" + strconv.Itoa(len(s.users))
    password = "password"
    s.users[username] = password
    
    // Create user in v1 backend
    // (implementation depends on chosen backend)
    createUser(s.T, s.backend, username, password)
    
    return username, password
}

func (s *Server) RunTCP() int {
    l, err := net.Listen("tcp", "127.0.0.1:0")
    if err != nil {
        s.T.Fatal(err)
    }
    s.listener = l
    port := l.Addr().(*net.TCPAddr).Port
    
    go func() {
        if err := s.server.Serve(l); err != nil {
            s.T.Error("Serve failed:", err)
        }
    }()
    
    s.T.Log("test server on port", port)
    return port
}

func (s *Server) Close() {
    if err := s.server.Close(); err != nil {
        s.T.Error(err)
    }
}
```

### 6.3 imaptest Integration

The existing `tests/imaptest_test.go` is well-structured. It needs:

1. **Build tag:** Already uses `//go:build imaptest` — correct.
2. **Test flags:** `--test.imaptest` (binary path), `--test.imaptest-dir` (scripted tests dir).
3. **Backend initialization:** The `utils.TestServer()` function must create a fully functional server backed by the adapter.

**Running imaptest:**
```bash
# Build imaptest from source (Dovecot's imaptest tool)
# https://github.com/dovecot/imaptest

go test -tags imaptest -v ./tests/ \
    -test.imaptest=/path/to/imaptest \
    -test.imaptest-dir=/path/to/imaptest/src/tests/
```

### 6.4 Known imaptest Considerations

imaptest is strict about:
- **Correct sequence number tracking** after EXPUNGE
- **Correct FLAGS responses** after STORE
- **Proper untagged responses** during SELECT
- **RECENT count accuracy** — v1 backends often don't track this perfectly

Expected failures to investigate:
- RECENT-related tests (v1 backends often return 0 for Recent)
- UID EXPUNGE tests (not supported without UIDPLUS)
- MOVE tests (depends on backend)
- Any IMAP4rev2-specific tests

### 6.5 Unit Tests

In addition to imaptest, write focused Go unit tests for:

1. **Type conversion functions** — roundtrip tests for envelope, body structure, search criteria, flags.
2. **Error mapping** — verify all v1 sentinel errors map correctly.
3. **NumSet conversion** — edge cases (*, n:*, empty sets).
4. **FetchItem string construction** — verify BODY[HEADER.FIELDS (Subject From)] etc.
5. **Update bridge** — concurrent SendUpdate calls, nil writer handling.

---

## 7. Edge Cases and Pitfalls

### 7.1 The `\Recent` Flag Problem
v1 backends track the `\Recent` flag. v2 (IMAP4rev2) deprecates it. The v2 server's `UpdateWriter.WriteNumRecent` only writes if IMAP4rev1 is active. The adapter should:
- Pass `Recent` from v1 `MailboxStatus` to `SelectData.NumRecent`.
- Include `\Recent` in flags if the v1 backend returns it.

### 7.2 Sequence Number Encoding
v2 `MailboxTracker`/`SessionTracker` handles sequence number remapping for concurrent sessions. Since the adapter does NOT use `MailboxTracker` (it delegates to the v1 backend's own tracking), sequence numbers from v1 are passed through directly.

**Risk:** If the v1 backend delivers EXPUNGE updates, the sequence numbers it provides must be correct relative to the client's view. The v1 forked backend's `Conn.SendUpdate` mechanism is designed for this, so it should work correctly.

### 7.3 Concurrent Access
The v2 server may call session methods concurrently (e.g., Poll during other operations). The v1 backend interface methods are documented to be called sequentially per user/mailbox. The adapter must ensure:
- Only one operation at a time on a given mailbox (use a mutex if needed).
- The update bridge is goroutine-safe (already designed with mutex).

### 7.4 BodySectionName Matching in Fetch Response
When v1 returns `msg.Body` map, the keys are `*BodySectionName` pointers. The adapter must match these back to the original requested sections. v1's `Message.GetBody(section)` uses a matching function. The adapter should iterate `msg.Body` directly — each key is the section that was fetched.

### 7.5 Literal Size Mismatch
v2 `LiteralReader.Size()` returns `int64`, v1 `Literal.Len()` returns `int`. For messages >2GB (unlikely but possible), truncation could occur. Document this limitation.

### 7.6 Empty Mailbox Search
`SearchMessages` with empty criteria should return all messages. Ensure the converted v1 criteria is truly empty (zero-value struct).

---

## 8. Dependencies

### go.mod additions needed:

```
require (
    github.com/emersion/go-imap v1.2.1
    github.com/emersion/go-imap/v2 v2.0.0-beta.8
)

replace github.com/emersion/go-imap => github.com/foxcpp/go-imap v1.0.0-beta.1.0.20220623182312-df940c324887
```

### Test dependencies (in a separate `tests/go.mod` or test-only imports):

```
require (
    github.com/foxcpp/go-imap-maildir v0.0.0-... // at 48f0034b77b9
)
```

---

## 9. File-by-File Implementation Specification

### 9.1 `adapter.go`

**Purpose:** Public API entry point.

**Contents:**
- `func WrapBackend(be backend.Backend) *imapserver.Options` — main adapter function.
- `func WrapBackendWithOptions(be backend.Backend, adapterOpts *AdapterOptions) *imapserver.Options` — extended version with options.
- `type AdapterOptions struct` — optional configuration (e.g., `EnableMove bool`).
- Capability set construction logic based on backend interface assertions.

### 9.2 `session.go`

**Purpose:** Core `imapserver.Session` implementation.

**Contains:**
- `type session struct` — implements `imapserver.Session`.
- All 17 `Session` interface methods:
  - `Close`, `Login`
  - `Select`, `Create`, `Delete`, `Rename`, `Subscribe`, `Unsubscribe`, `List`, `Status`, `Append`, `Poll`, `Idle`
  - `Unselect`, `Expunge`, `Search`, `Fetch`, `Store`, `Copy`
- `type sessionWithMove struct` — embeds `*session`, implements `SessionMove`.
- `type sessionWithAppendLimit struct` — embeds `*session`, implements `SessionAppendLimit`.
- `type sessionFull struct` — embeds all optional interfaces for max-capability backends.

### 9.3 `convert.go`

**Purpose:** All type conversion functions between v1 and v2.

**Contains:**
- `convertFlagsToV1`, `convertFlagsToV2`
- `convertNumSet`
- `convertEnvelope`, `convertAddress`, `convertAddresses`
- `convertBodyStructure`, `convertDisposition`
- `convertSearchCriteria`
- `convertStatusOptions` (v2 → v1 status items)
- `convertStatusData` (v1 → v2)
- `convertSelectData` (v1 → v2)
- `bodySectionToFetchItem`, `convertBodySectionName`
- `convertFetchOptions` (v2 `FetchOptions` → v1 `[]FetchItem`)
- `writeMessageToV2` (v1 `*Message` → v2 `FetchResponseWriter`)
- `type literalWrapper struct` — wraps v2 `LiteralReader` as v1 `Literal`

### 9.4 `updates.go`

**Purpose:** v1 update delivery bridge.

**Contains:**
- `type updateBridge struct` — implements `backend.Conn`.
- `func (b *updateBridge) SendUpdate(upd backend.Update) error`
- `func (b *updateBridge) setWriter(w *imapserver.UpdateWriter)`
- Internal queuing logic for updates arriving when no writer is set.

### 9.5 `errors.go`

**Purpose:** Error mapping.

**Contains:**
- `func convertError(err error) error` — maps v1 errors to v2 `*imap.Error`.

### 9.6 `tests/utils/server.go`

**Purpose:** Test server setup for imaptest.

**Contents:** As described in §6.2. Must be completed with actual backend initialization.

---

## 10. Checklist for Correctness Verification

Before considering the implementation complete, verify:

- [ ] LOGIN with valid credentials succeeds
- [ ] LOGIN with invalid credentials returns proper NO response
- [ ] SELECT returns correct FLAGS, PERMANENTFLAGS, EXISTS, RECENT, UIDNEXT, UIDVALIDITY, UNSEEN
- [ ] EXAMINE sets read-only mode
- [ ] CREATE/DELETE/RENAME mailboxes work correctly
- [ ] SUBSCRIBE/UNSUBSCRIBE work
- [ ] LIST with various patterns returns correct results
- [ ] LIST with empty pattern returns hierarchy delimiter
- [ ] STATUS returns correct values for all supported items
- [ ] APPEND stores message with correct flags and date
- [ ] FETCH FLAGS returns correct flags
- [ ] FETCH ENVELOPE returns correct parsed envelope
- [ ] FETCH BODYSTRUCTURE returns correct structure
- [ ] FETCH BODY[] returns full message
- [ ] FETCH BODY[HEADER] returns only headers
- [ ] FETCH BODY[TEXT] returns only body
- [ ] FETCH BODY[1] returns first MIME part
- [ ] FETCH BODY.PEEK[] does not set \Seen flag
- [ ] FETCH BODY[] sets \Seen flag
- [ ] STORE +FLAGS (\Deleted) adds flag
- [ ] STORE -FLAGS (\Seen) removes flag
- [ ] STORE FLAGS (\Flagged) replaces flags
- [ ] STORE FLAGS.SILENT variant does not return updated flags
- [ ] SEARCH by flag works
- [ ] SEARCH by date works
- [ ] SEARCH by header field works
- [ ] SEARCH OR/NOT combinations work
- [ ] UID FETCH/STORE/SEARCH/COPY work correctly
- [ ] COPY preserves flags and internal date
- [ ] EXPUNGE removes \Deleted messages and sends correct EXPUNGE responses
- [ ] CLOSE expunges and deselects
- [ ] IDLE properly blocks and receives updates
- [ ] POLL delivers pending updates
- [ ] Multiple concurrent sessions see correct updates
- [ ] LOGOUT properly cleans up resources
- [ ] CAPABILITY does not advertise unsupported extensions
- [ ] imaptest scripted tests pass (with documented exceptions)
