// This example demonstrates how to use the adapter with a simple in-memory backend.
//
// NOTE: This example requires a v1 backend that implements the *forked* go-imap v1 API.
// The standard go-imap/backend/memory from the upstream v1 has a different API.
// Use github.com/foxcpp/go-imap-maildir or github.com/foxcpp/go-imap-sql instead.
package main

import (
	"log"
	"net"

	"github.com/emersion/go-imap/v2/imapserver"
)

func main() {
	// For a working example, use a forked v1 backend like:
	//   import "github.com/foxcpp/go-imap-maildir"
	//   v1Backend := maildir.NewBackend("/path/to/maildir")
	//
	// The standard go-imap v1 memory backend has a different API
	// and won't work with this adapter.

	log.Fatal("This example needs to be updated with a real forked v1 backend")
	var v1Backend interface{} // placeholder

	// Wrap the v1 backend for v2 server
	// options := adapter.WrapBackend(v1Backend.(backend.Backend))
	var options *imapserver.Options

	// Optionally customize
	options.InsecureAuth = true // Allow unencrypted auth for testing

	// Create v2 IMAP server
	server := imapserver.New(options)

	// Start listening
	listener, err := net.Listen("tcp", "127.0.0.1:1143")
	if err != nil {
		log.Fatal(err)
	}
	defer listener.Close()

	log.Println("IMAP server listening on 127.0.0.1:1143")
	log.Println("Try connecting with: openssl s_client -connect 127.0.0.1:1143 -starttls imap")
	log.Println("Or use your favorite IMAP client with credentials: user / pass")

	if err := server.Serve(listener); err != nil {
		log.Fatal(err)
	}
}
