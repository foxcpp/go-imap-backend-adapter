package adapter

import (
	imapv2 "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	backend "github.com/emersion/go-imap/backend"
)

// AdapterOptions contains optional configuration for the adapter.
type AdapterOptions struct {
	// EnableMove enables MOVE extension support if the backend supports it.
	// If false, MOVE capability won't be advertised even if backend supports it.
	EnableMove bool
}

// WrapBackend creates a v2 imapserver.Options from a v1 backend.Backend.
// The returned Options can be further customized (TLS, logging, etc.) before
// passing to imapserver.New().
func WrapBackend(be backend.Backend) *imapserver.Options {
	return WrapBackendWithOptions(be, &AdapterOptions{
		EnableMove: true, // Default: enable MOVE if backend supports it
	})
}

// WrapBackendWithOptions is like WrapBackend but allows specifying adapter options.
func WrapBackendWithOptions(be backend.Backend, opts *AdapterOptions) *imapserver.Options {
	if opts == nil {
		opts = &AdapterOptions{EnableMove: true}
	}

	// Build capability set
	caps := imapv2.CapSet{
		imapv2.CapIMAP4rev1: {}, // Primary goal
		imapv2.CapIdle:      {}, // v1 Mailbox.Idle() maps directly
		imapv2.CapUnselect:  {}, // Handled automatically by v2 server
		imapv2.CapEnable:    {}, // Handled automatically by v2 server
		imapv2.CapSASLIR:    {}, // Handled automatically by v2 server
	}

	// Conditionally add MOVE capability
	if opts.EnableMove {
		// MOVE will be checked at runtime per-mailbox
		// We advertise it if enabled in options
		caps[imapv2.CapMove] = struct{}{}
	}

	// Check if backend supports append limit
	if _, ok := be.(backend.AppendLimitBackend); ok {
		// APPENDLIMIT will be handled via SessionAppendLimit interface
		// The capability is advertised automatically by the server
	}

	return &imapserver.Options{
		NewSession: func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			var sess imapserver.Session = &session{
				backend:    be,
				conn:       conn,
				enableMove: opts.EnableMove,
			}

			// Wrap with SessionAppendLimit if backend supports it
			if alb, ok := be.(backend.AppendLimitBackend); ok {
				sess = &sessionWithAppendLimit{
					session: sess.(*session),
					backend: alb,
				}
			}

			return sess, &imapserver.GreetingData{}, nil
		},
		Caps:         caps,
		InsecureAuth: true, // Delegate TLS policy to caller
	}
}
