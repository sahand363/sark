// Package devices is the relay between the panel and the user's own
// computers: the sark Chrome extension today, a folder helper later. A device
// opens one WebSocket to /api/devices/ws, proves who it is with its token (or
// pairs with a one-time code), and then answers requests from the server.
// docs/device-protocol.md describes the wire format.
package devices

import (
	"encoding/json"
	"fmt"
)

// ProtocolVersion is sent in "welcome"; a device refuses a newer major.
const ProtocolVersion = 1

// Message types.
const (
	TypeHello   = "hello"   // device -> server: {token, kind, name, version, capabilities, state}
	TypePair    = "pair"    // device -> server: {code, kind, name, version, capabilities}
	TypePaired  = "paired"  // server -> device: {device_id, token, name}
	TypeWelcome = "welcome" // server -> device: {device_id, name, protocol, config}
	TypeReq     = "req"     // either way: {id, method, params}
	TypeRes     = "res"     // answer: {id, result} or {id, error}
	TypeEvent   = "event"   // either way, no answer: {event, data}
	TypeChunk   = "chunk"   // device -> server: {id, data}, part of a streamed answer before its "res"
	TypePing    = "ping"
	TypePong    = "pong"
	TypeBye     = "bye" // server -> device before closing: {reason}; "revoked" means forget the token
)

// Device kinds.
const (
	KindChrome = "chrome" // the Chrome extension: capability "browser"
	KindNode   = "node"   // sark desktop on the user's PC: "models", "files", "shell"
)

// Message is one frame on the device socket. Unused fields are omitted.
type Message struct {
	Type   string          `json:"type"`
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`

	// hello / pair / paired / welcome
	Token        string          `json:"token,omitempty"`
	Code         string          `json:"code,omitempty"`
	Kind         string          `json:"kind,omitempty"`
	Name         string          `json:"name,omitempty"`
	Version      string          `json:"version,omitempty"`
	Capabilities []string        `json:"capabilities,omitempty"`
	State        json.RawMessage `json:"state,omitempty"`
	DeviceID     int64           `json:"device_id,omitempty"`
	Protocol     int             `json:"protocol,omitempty"`
	Config       json.RawMessage `json:"config,omitempty"`
	Reason       string          `json:"reason,omitempty"`
}

// Error codes a device or the server may return.
const (
	ErrCodeDenied      = "denied"      // policy refused it (deny list, scheme, tab outside the sark group)
	ErrCodeDisabled    = "disabled"    // the user turned sark off on that PC
	ErrCodeDeclined    = "declined"    // the user said no to a permission prompt
	ErrCodeStopped     = "stopped"     // the user pressed Stop while it ran
	ErrCodeNotFound    = "not_found"   // no such tab / method
	ErrCodeBadRequest  = "bad_request" // malformed params
	ErrCodeFailed      = "failed"      // the action itself failed (CDP error, navigation error)
	ErrCodeOffline     = "offline"     // server side: device not connected
	ErrCodeTimeout     = "timeout"     // server side: no answer in time
	ErrCodeDropped     = "dropped"     // server side: the connection dropped while the call waited
	ErrCodeUnsupported = "unsupported" // method unknown to this device kind
)

// Error is a structured failure.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Message
}

// IsCode reports whether err is a device Error with that code.
func IsCode(err error, code string) bool {
	if e, ok := err.(*Error); ok {
		return e.Code == code
	}
	return false
}

func errf(code, format string, a ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}
