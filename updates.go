package adapter

import (
	"sync"

	imapv2 "github.com/emersion/go-imap/v2"

	backend "github.com/emersion/go-imap/backend"
	"github.com/emersion/go-imap/v2/imapserver"
)

// updateBridge implements backend.Conn and bridges v1 updates to v2 UpdateWriter.
type updateBridge struct {
	mu            sync.Mutex
	updateWriter  *imapserver.UpdateWriter
	expungeWriter *imapserver.ExpungeWriter
}

// SendUpdate receives updates from v1 backend and forwards to v2 writer.
func (b *updateBridge) SendUpdate(upd backend.Update) error {
	b.mu.Lock()
	uw := b.updateWriter
	ew := b.expungeWriter
	b.mu.Unlock()

	switch u := upd.(type) {
	case *backend.ExpungeUpdate:
		if ew != nil {
			return ew.WriteExpunge(u.SeqNum)
		}
		if uw != nil {
			return uw.WriteExpunge(u.SeqNum)
		}

	case *backend.MessageUpdate:
		if uw != nil {
			return uw.WriteMessageFlags(u.SeqNum, imapv2.UID(u.Uid), convertFlagsToV2(u.Flags))
		}

	case *backend.MailboxUpdate:
		if uw != nil {
			if err := uw.WriteNumMessages(u.Messages); err != nil {
				return err
			}
			return uw.WriteNumRecent(u.Recent)
		}

	case *backend.StatusUpdate:
		// v2 doesn't have direct equivalent; ignore
		return nil

	case *backend.MailboxInfoUpdate:
		// v2 doesn't have direct equivalent; ignore
		return nil

	default:
		// Unknown update type; ignore
		return nil
	}

	return nil
}

// setUpdateWriter sets the active update writer.
func (b *updateBridge) setUpdateWriter(w *imapserver.UpdateWriter) {
	b.mu.Lock()
	b.updateWriter = w
	b.mu.Unlock()
}

// setExpungeWriter sets the active expunge writer.
func (b *updateBridge) setExpungeWriter(w *imapserver.ExpungeWriter) {
	b.mu.Lock()
	b.expungeWriter = w
	b.mu.Unlock()
}
