package adapter

import (
	"crypto/tls"
	"io"
	"time"

	"github.com/emersion/go-imap"
	backend "github.com/emersion/go-imap/backend"
	imapv2 "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
)

// session implements imapserver.Session for a v1 backend.
type session struct {
	backend backend.Backend
	conn    *imapserver.Conn

	user     backend.User    // nil until Login succeeds
	mailbox  backend.Mailbox // nil until Select succeeds
	mboxName string          // selected mailbox name
	readOnly bool            // EXAMINE vs SELECT

	// Bridge for delivering v1 updates into v2 writers
	updateBridge *updateBridge

	// Options
	enableMove bool
}

// sessionWithAppendLimit wraps a session to add SessionAppendLimit interface.
type sessionWithAppendLimit struct {
	*session
	backend backend.AppendLimitBackend
}

func (s *sessionWithAppendLimit) AppendLimit() uint32 {
	if limit := s.backend.CreateMessageLimit(); limit != nil {
		return *limit
	}
	return 0
}

// Login authenticates the user.
func (s *session) Login(username, password string) error {
	// Build ConnInfo from the v2 connection
	connInfo := &imap.ConnInfo{
		RemoteAddr: s.conn.NetConn().RemoteAddr(),
		LocalAddr:  s.conn.NetConn().LocalAddr(),
	}

	// Check if connection is TLS
	if tlsConn, ok := s.conn.NetConn().(*tls.Conn); ok {
		state := tlsConn.ConnectionState()
		connInfo.TLS = &state
	}

	// Call v1 backend Login
	user, err := s.backend.Login(connInfo, username, password)
	if err != nil {
		return convertError(err)
	}

	s.user = user
	return nil
}

// Select selects a mailbox.
func (s *session) Select(mailbox string, options *imapv2.SelectOptions) (*imapv2.SelectData, error) {
	if s.user == nil {
		return nil, &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}

	// Close previously selected mailbox if any
	if s.mailbox != nil {
		if err := s.mailbox.Close(); err != nil {
			// Log but don't fail - we're selecting a new mailbox
		}
		s.mailbox = nil
	}

	// Create update bridge
	if s.updateBridge == nil {
		s.updateBridge = &updateBridge{}
	}

	// Call v1 GetMailbox
	readOnly := options != nil && options.ReadOnly
	status, mbox, err := s.user.GetMailbox(mailbox, readOnly, s.updateBridge)
	if err != nil {
		return nil, convertError(err)
	}

	s.mailbox = mbox
	s.mboxName = mailbox
	s.readOnly = readOnly

	// Convert v1 MailboxStatus to v2 SelectData
	return convertSelectData(status), nil
}

// Create creates a mailbox.
func (s *session) Create(mailbox string, options *imapv2.CreateOptions) error {
	if s.user == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}
	return convertError(s.user.CreateMailbox(mailbox))
}

// Delete deletes a mailbox.
func (s *session) Delete(mailbox string) error {
	if s.user == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}
	return convertError(s.user.DeleteMailbox(mailbox))
}

// Rename renames a mailbox.
func (s *session) Rename(mailbox, newName string, options *imapv2.RenameOptions) error {
	if s.user == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}
	return convertError(s.user.RenameMailbox(mailbox, newName))
}

// Subscribe subscribes to a mailbox.
func (s *session) Subscribe(mailbox string) error {
	if s.user == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}
	return convertError(s.user.SetSubscribed(mailbox, true))
}

// Unsubscribe unsubscribes from a mailbox.
func (s *session) Unsubscribe(mailbox string) error {
	if s.user == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}
	return convertError(s.user.SetSubscribed(mailbox, false))
}

// List lists mailboxes.
func (s *session) List(w *imapserver.ListWriter, ref string, patterns []string, options *imapv2.ListOptions) error {
	if s.user == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}

	// Handle empty pattern (hierarchy delimiter request)
	if len(patterns) == 1 && patterns[0] == "" {
		// Return delimiter only
		// v1 backends typically use "/" but we'll try to get it from a mailbox
		mboxes, err := s.user.ListMailboxes(false)
		if err != nil {
			return convertError(err)
		}
		delim := rune('/')
		if len(mboxes) > 0 && len(mboxes[0].Delimiter) > 0 {
			delim = rune(mboxes[0].Delimiter[0])
		}
		return w.WriteList(&imapv2.ListData{
			Attrs: []imapv2.MailboxAttr{imapv2.MailboxAttrNoSelect},
			Delim: delim,
		})
	}

	// Get mailbox list from v1 backend
	subscribed := options != nil && options.SelectSubscribed
	mboxes, err := s.user.ListMailboxes(subscribed)
	if err != nil {
		return convertError(err)
	}

	// Filter and write results
	for _, info := range mboxes {
		// Get delimiter
		delim := rune(0)
		if len(info.Delimiter) > 0 {
			delim = rune(info.Delimiter[0])
		}

		// Check if mailbox matches any pattern
		matched := false
		for _, pattern := range patterns {
			if imapserver.MatchList(info.Name, delim, ref, pattern) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}

		// Convert to ListData
		listData := &imapv2.ListData{
			Mailbox: info.Name,
			Delim:   delim,
			Attrs:   convertMailboxAttrs(info.Attributes),
		}

		// Handle LIST-STATUS optimization if requested
		if options != nil && options.ReturnStatus != nil {
			statusData, err := s.Status(info.Name, options.ReturnStatus)
			if err == nil {
				listData.Status = statusData
			}
			// Ignore error - LIST-STATUS is optional optimization
		}

		if err := w.WriteList(listData); err != nil {
			return err
		}
	}

	return nil
}

// Status returns mailbox status.
func (s *session) Status(mailbox string, options *imapv2.StatusOptions) (*imapv2.StatusData, error) {
	if s.user == nil {
		return nil, &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}

	// Convert v2 StatusOptions to v1 StatusItems
	items := convertStatusOptions(options)

	// Call v1 Status
	status, err := s.user.Status(mailbox, items)
	if err != nil {
		return nil, convertError(err)
	}

	// Convert v1 MailboxStatus to v2 StatusData
	return convertStatusData(status, options), nil
}

// Append appends a message to a mailbox.
func (s *session) Append(mailbox string, r imapv2.LiteralReader, options *imapv2.AppendOptions) (*imapv2.AppendData, error) {
	if s.user == nil {
		return nil, &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "Not authenticated",
		}
	}

	// Convert flags
	flags := convertFlagsToV1(options.Flags)

	// Wrap LiteralReader as v1 Literal
	literal := &literalWrapper{LiteralReader: r}

	// Get time (use current time if not specified)
	date := options.Time
	if date.IsZero() {
		date = time.Now()
	}

	// Call v1 CreateMessage
	err := s.user.CreateMessage(mailbox, flags, date, literal, s.mailbox)
	if err != nil {
		return nil, convertError(err)
	}

	// v1 doesn't return UID, so return empty AppendData
	return &imapv2.AppendData{}, nil
}

// Fetch fetches messages.
func (s *session) Fetch(w *imapserver.FetchWriter, numSet imapv2.NumSet, options *imapv2.FetchOptions) error {
	if s.mailbox == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "No mailbox selected",
		}
	}

	// Convert NumSet to v1 SeqSet
	uid, seqset := convertNumSet(numSet)

	// Convert FetchOptions to v1 FetchItems
	items := convertFetchOptions(options)

	// Create channel for receiving messages
	ch := make(chan *imap.Message, 10)
	done := make(chan error, 1)

	// Start fetching in background
	go func() {
		done <- s.mailbox.ListMessages(uid, seqset, items, ch)
	}()

	// Process messages
	for msg := range ch {
		respWriter := w.CreateMessage(msg.SeqNum)
		if err := writeV1MessageToV2(respWriter, msg, options); err != nil {
			return err
		}
		if err := respWriter.Close(); err != nil {
			return err
		}
	}

	// Wait for completion
	return convertError(<-done)
}

// Store stores message flags.
func (s *session) Store(w *imapserver.FetchWriter, numSet imapv2.NumSet, flags *imapv2.StoreFlags, options *imapv2.StoreOptions) error {
	if s.mailbox == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "No mailbox selected",
		}
	}

	// Convert NumSet
	uid, seqset := convertNumSet(numSet)

	// Convert operation
	var op imap.FlagsOp
	switch flags.Op {
	case imapv2.StoreFlagsSet:
		op = imap.SetFlags
	case imapv2.StoreFlagsAdd:
		op = imap.AddFlags
	case imapv2.StoreFlagsDel:
		op = imap.RemoveFlags
	}

	// Convert flags
	flagStrings := convertFlagsToV1(flags.Flags)

	// Call v1 UpdateMessagesFlags
	err := s.mailbox.UpdateMessagesFlags(uid, seqset, op, flags.Silent, flagStrings)
	if err != nil {
		return convertError(err)
	}

	// For non-silent STORE, fetch updated flags
	if !flags.Silent {
		fetchOpts := &imapv2.FetchOptions{
			Flags: true,
			UID:   true,
		}
		return s.Fetch(w, numSet, fetchOpts)
	}

	return nil
}

// Search searches for messages.
func (s *session) Search(kind imapserver.NumKind, criteria *imapv2.SearchCriteria, options *imapv2.SearchOptions) (*imapv2.SearchData, error) {
	if s.mailbox == nil {
		return nil, &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "No mailbox selected",
		}
	}

	// Convert kind to uid bool
	uid := kind == imapserver.NumKindUID

	// Convert SearchCriteria
	v1Criteria := convertSearchCriteria(criteria)

	// Call v1 SearchMessages
	results, err := s.mailbox.SearchMessages(uid, v1Criteria)
	if err != nil {
		return nil, convertError(err)
	}

	// Convert results to SearchData
	return convertSearchResults(results, uid), nil
}

// Copy copies messages.
func (s *session) Copy(numSet imapv2.NumSet, dest string) (*imapv2.CopyData, error) {
	if s.mailbox == nil {
		return nil, &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "No mailbox selected",
		}
	}

	// Convert NumSet
	uid, seqset := convertNumSet(numSet)

	// Call v1 CopyMessages
	err := s.mailbox.CopyMessages(uid, seqset, dest)
	if err != nil {
		return nil, convertError(err)
	}

	// v1 doesn't return UID mapping, so return empty CopyData
	return &imapv2.CopyData{}, nil
}

// Expunge expunges messages.
func (s *session) Expunge(w *imapserver.ExpungeWriter, uids *imapv2.UIDSet) error {
	if s.mailbox == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "No mailbox selected",
		}
	}

	// UID EXPUNGE is not supported (requires UIDPLUS)
	if uids != nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeNo,
			Text: "UID EXPUNGE not supported",
		}
	}

	// Set update writer to receive expunge notifications
	s.updateBridge.setExpungeWriter(w)
	defer s.updateBridge.setExpungeWriter(nil)

	// Call v1 Expunge
	err := s.mailbox.Expunge()
	if err != nil {
		return convertError(err)
	}

	// Poll to flush any pending expunge notifications
	if err := s.mailbox.Poll(true); err != nil {
		return convertError(err)
	}

	return nil
}

// Poll polls for updates.
func (s *session) Poll(w *imapserver.UpdateWriter, allowExpunge bool) error {
	if s.mailbox == nil {
		return nil
	}

	// Set update writer
	s.updateBridge.setUpdateWriter(w)
	defer s.updateBridge.setUpdateWriter(nil)

	// Call v1 Poll
	return convertError(s.mailbox.Poll(allowExpunge))
}

// Idle idles for updates.
func (s *session) Idle(w *imapserver.UpdateWriter, stop <-chan struct{}) error {
	if s.mailbox == nil {
		// No mailbox selected, just block until stopped
		<-stop
		return nil
	}

	// Set update writer
	s.updateBridge.setUpdateWriter(w)
	defer s.updateBridge.setUpdateWriter(nil)

	// Call v1 Idle
	s.mailbox.Idle(stop)
	return nil
}

// Unselect unselects the current mailbox.
func (s *session) Unselect() error {
	if s.mailbox == nil {
		return nil
	}

	err := s.mailbox.Close()
	s.mailbox = nil
	s.mboxName = ""
	s.readOnly = false
	return convertError(err)
}

// Close closes the session.
func (s *session) Close() error {
	// Close mailbox if selected
	if s.mailbox != nil {
		s.mailbox.Close()
		s.mailbox = nil
	}

	// Logout user if logged in
	if s.user != nil {
		err := s.user.Logout()
		s.user = nil
		return convertError(err)
	}

	return nil
}

// Move moves messages (conditional support).
func (s *session) Move(w *imapserver.MoveWriter, numSet imapv2.NumSet, dest string) error {
	if !s.enableMove {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeNo,
			Text: "MOVE not enabled",
		}
	}

	if s.mailbox == nil {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeBad,
			Text: "No mailbox selected",
		}
	}

	// Check if mailbox supports MOVE
	moveMbox, ok := s.mailbox.(backend.MoveMailbox)
	if !ok {
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeNo,
			Text: "MOVE not supported by backend",
		}
	}

	// Convert NumSet
	uid, seqset := convertNumSet(numSet)

	// Call v1 MoveMessages
	return convertError(moveMbox.MoveMessages(uid, seqset, dest))
}

// literalWrapper wraps v2 LiteralReader as v1 Literal.
type literalWrapper struct {
	imapv2.LiteralReader
}

func (w *literalWrapper) Len() int {
	size := w.Size()
	if size > int64(int(^uint(0)>>1)) {
		// Size exceeds int max, truncate
		return int(^uint(0) >> 1)
	}
	return int(size)
}

func (w *literalWrapper) Read(p []byte) (n int, err error) {
	return w.LiteralReader.Read(p)
}

func (w *literalWrapper) WriteTo(wr io.Writer) (n int64, err error) {
	// If LiteralReader implements WriteTo, use it
	if wt, ok := w.LiteralReader.(io.WriterTo); ok {
		return wt.WriteTo(wr)
	}
	// Otherwise use io.Copy
	return io.Copy(wr, w.LiteralReader)
}
