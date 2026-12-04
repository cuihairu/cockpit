// Guacamole instruction protocol layer (split out of main.go by responsibility): instruction codec, tunnel session
// (read loop/heartbeat/clipboard stream bypass/client obligations), wait primitives, keyboard input.
package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

func guacEncode(opcode string, args ...string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d.%s", len(opcode), opcode)
	for _, a := range args {
		fmt.Fprintf(&sb, ",%d.%s", len(a), a)
	}
	sb.WriteString(";")
	return sb.String()
}

type instr struct {
	Opcode string
	Args   []string
}

// guacSession is one Guacamole tunnel (browser's perspective)
type guacSession struct {
	ws        *websocket.Conn
	sessionID string // session UUID from the gateway's first internal instruction
	instrCh   chan instr
	errCh     chan error
	opCounts  map[string]int
	mu        sync.Mutex
	closed    bool

	// clipboard stream bypass: the server's clipboard stream emits blob instructions at high frequency (rendering img streams
	// are also blob), and instrCh's <200 buffered condition would squeeze them out—stream data is assembled in place inside readLoop
	// and delivered via clipCh once complete
	clipMu  sync.Mutex
	clipIdx string
	clipB64 strings.Builder
	clipCh  chan string

	pingStop chan struct{}
}

// wsBase http(s):// → ws(s)://
func wsBase() string {
	return strings.Replace(*apiBase, "http://", "ws://", 1)
}

func dialGuac(ticket string) (*guacSession, error) {
	ws, _, err := websocket.DefaultDialer.Dial(wsBase()+"/api/remote/guacamole?ticket="+ticket, nil)
	if err != nil {
		return nil, err
	}
	gs := &guacSession{
		ws:       ws,
		instrCh:  make(chan instr, 256),
		errCh:    make(chan error, 4),
		opCounts: map[string]int{},
		clipCh:   make(chan string, 4),
		pingStop: make(chan struct{}),
	}
	go gs.readLoop()
	go gs.pingLoop(pingInterval)
	// first instruction: the gateway's internal UUID instruction (single element, empty opcode)
	select {
	case in := <-gs.instrCh:
		if in.Opcode == "" && len(in.Args) == 1 {
			gs.sessionID = in.Args[0]
		} else {
			return gs, fmt.Errorf("首条指令非内部 UUID: %+v", in)
		}
	case err := <-gs.errCh:
		return gs, err
	case <-time.After(dialFirstInstrWait):
		return gs, fmt.Errorf("等待网关 UUID 指令超时")
	}
	return gs, nil
}

func (gs *guacSession) readLoop() {
	var buf []byte
	// blocking read, no deadline: after a read error (including timeout) gorilla enters the failed
	// state, and a further read panics outright with "repeated read on failed websocket
	// connection"—the ping heartbeat is handled by the independent pingLoop goroutine
	for {
		_, data, err := gs.ws.ReadMessage()
		if err != nil {
			gs.errCh <- err
			return
		}
		buf = append(buf, data...)
		for {
			i := bytes.IndexByte(buf, ';')
			if i < 0 {
				break
			}
			raw := buf[:i+1]
			buf = buf[i+1:]
			if in, ok := parseInstr(raw); ok {
				gs.mu.Lock()
				gs.opCounts[in.Opcode]++
				gs.mu.Unlock()
				gs.clipboardStream(in)
				gs.clientObligations(in)
				if in.Opcode == "clipboard" || in.Opcode == "ready" || in.Opcode == "error" ||
					in.Opcode == "disconnect" || len(gs.instrCh) < 200 {
					gs.instrCh <- in
				}
			}
		}
	}
}

// pingLoop heartbeat: common-js's WebSocketTunnel sends an internal ping every ~1s and the gateway
// echoes it back verbatim; the probe performs the same obligation (guacd judges "User is not responding" after 15s without instructions).
// The interval is captured from a parameter value (same discipline as driftScanLoop): the goroutine body does not read the package-level injected
// var—a leaked instance waking up to read it and the test cleanup's injection-restore write would not form a data race otherwise
func (gs *guacSession) pingLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-gs.pingStop:
			return
		case <-ticker.C:
			gs.send("", "ping", strconv.FormatInt(time.Now().UnixMilli(), 10))
		}
	}
}

// clipboardStream assembles the server's clipboard stream in place (clipboard,<idx>,<mime>; →
// blob,<idx>,<b64>;* → end,<idx>;), decoding and delivering to clipCh once complete
func (gs *guacSession) clipboardStream(in instr) {
	gs.clipMu.Lock()
	defer gs.clipMu.Unlock()
	switch in.Opcode {
	case "clipboard":
		ev("[clipdbg] clipboard args=%v", in.Args)
		if len(in.Args) > 0 {
			gs.clipIdx = in.Args[0]
			gs.clipB64.Reset()
		}
	case "blob":
		if len(in.Args) >= 2 && in.Args[0] == gs.clipIdx {
			gs.clipB64.WriteString(in.Args[1])
		}
	case "end":
		if len(in.Args) > 0 && in.Args[0] == gs.clipIdx {
			dec, err := base64.StdEncoding.DecodeString(gs.clipB64.String())
			if err != nil {
				dec = []byte("B64_ERR:" + gs.clipB64.String())
			}
			select {
			case gs.clipCh <- string(dec):
			default:
			}
		}
	}
}

// clientObligations fulfills the official client obligations (skipping them stalls guacd flow control / causes disconnects):
//   - streaming instructions such as blob/img/argv → ack.<idx>,OK,0; (guacd flow control waits for acks; unacked heavy
//     VNC/RDP img streams trigger "User is not responding" and the stream is cut)
//   - sync → echo back a sync with the same timestamp (frame-level flow control, same as common-js display.flush)
func (gs *guacSession) clientObligations(in instr) {
	switch in.Opcode {
	case "blob", "img", "argv", "audio", "file", "pipe", "end":
		if len(in.Args) > 0 {
			gs.send("ack", in.Args[0], "OK", "0")
		}
	case "sync":
		if len(in.Args) > 0 {
			gs.send("sync", in.Args[0])
		}
	}
}

// parseInstr parses one semicolon-terminated Guacamole instruction
func parseInstr(raw []byte) (instr, bool) {
	s := strings.TrimSuffix(string(raw), ";")
	if s == "" {
		return instr{}, false
	}
	parts := strings.Split(s, ",")
	out := instr{}
	for _, p := range parts {
		dot := strings.IndexByte(p, '.')
		if dot < 0 {
			return instr{}, false
		}
		out.Args = append(out.Args, p[dot+1:])
	}
	if len(out.Args) == 0 {
		return instr{}, false
	}
	out.Opcode = out.Args[0]
	out.Args = out.Args[1:]
	return out, true
}

func (gs *guacSession) send(opcode string, args ...string) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	_ = gs.ws.WriteMessage(websocket.TextMessage, []byte(guacEncode(opcode, args...)))
}

// waitReady waits for guacd's ready instruction (the authoritative connection-success signal)
func (gs *guacSession) waitReady(timeout time.Duration) error {
	deadline := time.After(timeout)
	for {
		select {
		case in := <-gs.instrCh:
			if in.Opcode == "ready" {
				return nil
			}
			if in.Opcode == "error" {
				return fmt.Errorf("guacd error: %v", in.Args)
			}
			if in.Opcode == "disconnect" {
				return fmt.Errorf("guacd disconnect: %v", in.Args)
			}
		case err := <-gs.errCh:
			return fmt.Errorf("ws 断开: %v", err)
		case <-deadline:
			return fmt.Errorf("等待 ready 超时")
		}
	}
}

// waitClipboardData waits for one clipboard stream payload assembled by the readLoop bypass
func (gs *guacSession) waitClipboardData(timeout time.Duration) (string, bool) {
	select {
	case got := <-gs.clipCh:
		return got, true
	case <-gs.errCh:
		return "", false
	case <-time.After(timeout):
		return "", false
	}
}

// waitForOpcode waits for a given opcode (consuming other instructions)
func (gs *guacSession) waitForOpcode(op string, timeout time.Duration) (instr, bool) {
	deadline := time.After(timeout)
	for {
		select {
		case in := <-gs.instrCh:
			if in.Opcode == op {
				return in, true
			}
		case <-gs.errCh:
			return instr{}, false
		case <-deadline:
			return instr{}, false
		}
	}
}

// keysym constants (X11)
const (
	keyEnter  = 0xFF0D
	keyEsc    = 0xFF1B
	keyCtrlL  = 0xFFE3
	keyShiftL = 0xFFE1
)

// typeText sends press/release character by character
func (gs *guacSession) typeText(s string) {
	for _, r := range s {
		gs.send("key", strconv.Itoa(int(r)), "1")
		gs.send("key", strconv.Itoa(int(r)), "0")
		time.Sleep(8 * time.Millisecond)
	}
}

func (gs *guacSession) typeLine(s string) {
	gs.typeText(s)
	gs.send("key", strconv.Itoa(keyEnter), "1")
	gs.send("key", strconv.Itoa(keyEnter), "0")
}

func (gs *guacSession) count(op string) int {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	return gs.opCounts[op]
}

func (gs *guacSession) totalOps() int {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	n := 0
	for _, c := range gs.opCounts {
		n += c
	}
	return n
}

func (gs *guacSession) close() {
	if gs == nil || gs.closed {
		return
	}
	gs.closed = true
	close(gs.pingStop)
	_ = gs.ws.Close()
}
