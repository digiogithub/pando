// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package ipc

import (
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/go-zeromq/zmq4"
)

// Bus authentication
//
// Both bus sockets (PUB for events, ROUTER for JSON-RPC) authenticate every
// peer at connection time with the ZMTP PLAIN mechanism, using the per-workdir
// IPC token (token.go) as the password. A peer that does not present the token
// never completes the ZMTP handshake, so it is never added to the socket: it
// can neither send a JSON-RPC request nor receive a single PUB event.
//
// Why PLAIN with our own server side, and not the alternatives:
//
//   - go-zeromq/zmq4 (v0.17.0) ships a PLAIN mechanism whose server side does
//     NOT check the credentials (validateHello accepts anything), and no CURVE
//     implementation. The zmq4.Security interface is pluggable though, so this
//     file implements PLAIN with a real constant-time password check. It is
//     wire-compatible with ZMTP PLAIN (RFC 24) and covers PUB and ROUTER with
//     one mechanism, which a per-request "auth" field cannot do for PUB.
//   - Encrypting/MACing every PUB envelope would protect event content but not
//     stop unauthenticated peers from connecting, and would need a second
//     scheme for the ROUTER. Connection-level auth is one check for both.
//   - PLAIN sends the token and the traffic in clear. The bus only listens on
//     127.0.0.1, and sniffing loopback traffic needs root/CAP_NET_RAW, which
//     can read the 0600 token file anyway; so confidentiality against other
//     unprivileged local users holds without CURVE.
//
// Peers speaking the NULL mechanism (Pando versions before the IPC token)
// fail the greeting with a mechanism mismatch and are rejected.

const (
	// plainUser is the PLAIN username. Only the password (the token) matters.
	plainUser = "pando"

	// plainErrReason is the ZMTP ERROR reason sent to a rejected peer.
	plainErrReason = "invalid IPC token"
)

// tokenSecurity implements zmq4.Security (ZMTP PLAIN) authenticated by token.
// One value is shared by every connection of a socket, so it is immutable.
type tokenSecurity struct {
	token []byte
}

// newTokenSecurity returns the security mechanism for token, which must not be
// empty (callers check with ErrNoToken first).
func newTokenSecurity(token string) zmq4.Security {
	return &tokenSecurity{token: []byte(token)}
}

// Type returns the ZMTP mechanism name sent in the greeting.
func (*tokenSecurity) Type() zmq4.SecurityType { return zmq4.PlainSecurity }

// Handshake runs the PLAIN handshake. As server it rejects (and closes) any
// connection whose HELLO password is not the token.
func (s *tokenSecurity) Handshake(conn *zmq4.Conn, server bool) error {
	if server {
		return s.serverHandshake(conn)
	}
	return s.clientHandshake(conn)
}

func (s *tokenSecurity) serverHandshake(conn *zmq4.Conn) error {
	cmd, err := conn.RecvCmd()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: receive HELLO: %w", err)
	}
	if cmd.Name != zmq4.CmdHello {
		_ = conn.SendCmd(zmq4.CmdError, errorBody(plainErrReason))
		_ = conn.Close()
		return errors.New("ipc: auth: expected HELLO")
	}
	_, pass, err := parseHello(cmd.Body)
	if err != nil || len(s.token) == 0 || subtle.ConstantTimeCompare(pass, s.token) != 1 {
		_ = conn.SendCmd(zmq4.CmdError, errorBody(plainErrReason))
		_ = conn.Close()
		return errors.New("ipc: auth: peer rejected: invalid IPC token")
	}

	if err := conn.SendCmd(zmq4.CmdWelcome, nil); err != nil {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: send WELCOME: %w", err)
	}
	cmd, err = conn.RecvCmd()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: receive INITIATE: %w", err)
	}
	if cmd.Name != zmq4.CmdInitiate {
		_ = conn.Close()
		return errors.New("ipc: auth: expected INITIATE")
	}
	if err := readPeerMeta(conn, cmd.Body); err != nil {
		_ = conn.Close()
		return err
	}
	raw, err := conn.Meta.MarshalZMTP()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: metadata: %w", err)
	}
	if err := conn.SendCmd(zmq4.CmdReady, raw); err != nil {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: send READY: %w", err)
	}
	return nil
}

func (s *tokenSecurity) clientHandshake(conn *zmq4.Conn) error {
	if len(plainUser) > 255 || len(s.token) > 255 {
		return errors.New("ipc: auth: credentials too long")
	}
	hello := make([]byte, 0, 2+len(plainUser)+len(s.token))
	hello = append(hello, byte(len(plainUser)))
	hello = append(hello, plainUser...)
	hello = append(hello, byte(len(s.token)))
	hello = append(hello, s.token...)
	if err := conn.SendCmd(zmq4.CmdHello, hello); err != nil {
		return fmt.Errorf("ipc: auth: send HELLO: %w", err)
	}

	cmd, err := conn.RecvCmd()
	if err != nil {
		return fmt.Errorf("ipc: auth: receive WELCOME: %w", err)
	}
	if cmd.Name == zmq4.CmdError {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: rejected by the bus (%s): %w", errorReason(cmd.Body), ErrUnauthorized)
	}
	if cmd.Name != zmq4.CmdWelcome {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: expected WELCOME, got %q", cmd.Name)
	}

	raw, err := conn.Meta.MarshalZMTP()
	if err != nil {
		return fmt.Errorf("ipc: auth: metadata: %w", err)
	}
	if err := conn.SendCmd(zmq4.CmdInitiate, raw); err != nil {
		return fmt.Errorf("ipc: auth: send INITIATE: %w", err)
	}
	cmd, err = conn.RecvCmd()
	if err != nil {
		return fmt.Errorf("ipc: auth: receive READY: %w", err)
	}
	if cmd.Name != zmq4.CmdReady {
		_ = conn.Close()
		return fmt.Errorf("ipc: auth: expected READY, got %q", cmd.Name)
	}
	if err := readPeerMeta(conn, cmd.Body); err != nil {
		_ = conn.Close()
		return err
	}
	return nil
}

// readPeerMeta decodes the peer metadata of INITIATE/READY into conn.Peer.Meta
// and checks the peer socket type.
//
// zmq4's Metadata.UnmarshalZMTP indexes the body without full bounds checks
// (a truncated property panics, which would kill the accept goroutine and the
// process), so the body is validated first. The socket-type check duplicates
// the one zmq4 runs after the handshake, because zmq4 then returns without
// closing the connection (leaking its descriptor); failing here closes it.
func readPeerMeta(conn *zmq4.Conn, body []byte) error {
	if !validZMTPMetadata(body) {
		return errors.New("ipc: auth: malformed peer metadata")
	}
	if err := conn.Peer.Meta.UnmarshalZMTP(body); err != nil {
		return fmt.Errorf("ipc: auth: peer metadata: %w", err)
	}
	peer := zmq4.SocketType(conn.Peer.Meta[zmtpSocketTypeKey])
	local := zmq4.SocketType(conn.Meta[zmtpSocketTypeKey])
	if !peer.IsCompatible(local) {
		return fmt.Errorf("ipc: auth: peer socket type %q not compatible with %q", peer, local)
	}
	return nil
}

// zmtpSocketTypeKey is the ZMTP metadata property naming the socket type, as
// zmq4 stores it in Conn.Meta / Conn.Peer.Meta.
const zmtpSocketTypeKey = "Socket-Type"

// validZMTPMetadata reports whether body is a well-formed sequence of ZMTP
// properties: name-len(1) name value-len(4, big endian) value.
func validZMTPMetadata(body []byte) bool {
	for i := 0; i < len(body); {
		klen := int(body[i])
		i++
		if klen > len(body)-i || len(body)-i-klen < 4 {
			return false
		}
		i += klen
		vlen := binary.BigEndian.Uint32(body[i : i+4])
		i += 4
		if uint64(vlen) > uint64(len(body)-i) {
			return false
		}
		i += int(vlen)
	}
	return true
}

// Encrypt is the identity: PLAIN does not encrypt (see the package comment).
func (*tokenSecurity) Encrypt(w io.Writer, data []byte) (int, error) { return w.Write(data) }

// Decrypt is the identity: PLAIN does not encrypt.
func (*tokenSecurity) Decrypt(w io.Writer, data []byte) (int, error) { return w.Write(data) }

// parseHello splits a PLAIN HELLO body into username and password.
func parseHello(body []byte) (user, pass []byte, err error) {
	if len(body) < 1 {
		return nil, nil, errors.New("short HELLO")
	}
	n := int(body[0])
	if len(body) < 1+n+1 {
		return nil, nil, errors.New("short HELLO")
	}
	user = body[1 : 1+n]
	body = body[1+n:]
	n = int(body[0])
	if len(body) != 1+n {
		return nil, nil, errors.New("malformed HELLO")
	}
	return user, body[1:], nil
}

// errorBody encodes a ZMTP ERROR command body (length-prefixed reason).
func errorBody(reason string) []byte {
	if len(reason) > 255 {
		reason = reason[:255]
	}
	return append([]byte{byte(len(reason))}, reason...)
}

// errorReason decodes a ZMTP ERROR command body.
func errorReason(body []byte) string {
	if len(body) < 1 || len(body) < 1+int(body[0]) {
		return "unknown"
	}
	return string(body[1 : 1+int(body[0])])
}

var _ zmq4.Security = (*tokenSecurity)(nil)
