package adapter

import (
	imapv2 "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	backend "github.com/emersion/go-imap/backend"
)

// convertError converts v1 backend errors to v2 imap.Error.
func convertError(err error) error {
	if err == nil {
		return nil
	}

	switch err {
	case backend.ErrInvalidCredentials:
		return imapserver.ErrAuthFailed

	case backend.ErrNoSuchMailbox:
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeNo,
			Code: imapv2.ResponseCodeNonExistent,
			Text: "No such mailbox",
		}

	case backend.ErrMailboxAlreadyExists:
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeNo,
			Code: imapv2.ResponseCodeAlreadyExists,
			Text: "Mailbox already exists",
		}

	case backend.ErrTooBig:
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeNo,
			Code: imapv2.ResponseCodeTooBig,
			Text: "Message too large",
		}

	default:
		// Wrap generic errors as NO responses
		return &imapv2.Error{
			Type: imapv2.StatusResponseTypeNo,
			Text: err.Error(),
		}
	}
}
