// Package adapter provides a bridge between go-imap v1 backends and go-imap v2 server.
//
// This adapter wraps a v1 backend.Backend (from github.com/foxcpp/go-imap, the forked v1)
// and exposes it as a v2 imapserver.Session, enabling v1 backend implementations to work
// with the v2 IMAP server.
//
// Basic usage:
//
//	v1Backend := maildir.NewBackend("/path/to/maildir")
//	options := adapter.WrapBackend(v1Backend)
//	server := imapserver.New(options)
//	listener, _ := net.Listen("tcp", ":143")
//	server.Serve(listener)
//
// The adapter implements full IMAP4rev1 support with automatic capability detection
// based on the v1 backend's interface implementations.
package adapter
