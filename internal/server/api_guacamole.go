package server

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/audit"
	"github.com/cuihairu/cockpit/internal/protocol"
	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// Guacamole gateway (see docs/remote-desktop-guacamole-design.md D2/D3/D4):
// The browser ↔ server leg is WebSocket (text frames are the Guacamole instruction stream), server ↔
// guacd leg is TCP (Guacamole native protocol). The gateway is only a bidirectional byte pipe -- **it does not parse
// instruction content** (handshake instruction construction excepted); protocol evolution is left for guacamole-common-js and guacd
// to align between themselves (see the design risks section "chunk/base64 rules copied verbatim from the official Tunnel").
//
// Reuses the existing remote-control infrastructure: one-time tickets (ticket.go), egress policy
// (matchRemoteEgress), audit (auditRemoteStart/End).

// guacdAddrEnv guacd address (reverse-proxy target of the Go gateway). Defaults to same-host loopback; for cross-host deployments
// it points at the guacd host's internal address (see deployments/guacd/README.md).
const guacdAddrEnv = "GUACD_ADDR"

// guacdDefaultAddr default guacd address
const guacdDefaultAddr = "127.0.0.1:4822"

// guacdDialTimeout timeout for dialing guacd
const guacdDialTimeout = 10 * time.Second

// guacdHandshakeTimeout guacd handshake read deadline (select response). Made a var only so tests can
// inject a short deadline; the default is the production value. If guacd stalls, ReadString blocks forever,
// leaking handler goroutines/connections/listeners/ledger entries (G5); with a deadline it times out and finishes.
var guacdHandshakeTimeout = 15 * time.Second

// dialGuacd the TCP dial call site for guacd. Made a var (not inlined) only so tests can inject a mock conn --
// the select write failure branch needs guacdConn.Write to error immediately, while TCP RST timing
// (loopback write buffer + goroutine scheduling) is inherently nondeterministic; production behavior is unchanged
// (it always calls net.DialTimeout).
var dialGuacd = func(addr string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("tcp", addr, timeout)
}

// guacamoleReadBuf read buffer for the guacd→WS leg (Guacamole instructions are text lines carrying base64
// blobs, a single one can be large). The upgrader is constructed per request (subprotocol echo varies by ticket),
// see step 4 of handleGuacamoleWebSocket.
const guacamoleReadBuf = 256 * 1024

// guacdAddr returns the guacd address (overridable via GUACD_ADDR).
func guacdAddr() string {
	if v := os.Getenv(guacdAddrEnv); v != "" {
		return v
	}
	return guacdDefaultAddr
}

// guacSessions live session index (sessionID -> session), symmetric with terminal's
// terminalSessions -- previously guacamole sessions were handler-local variables,
// unreachable from the control plane (session ledger / DELETE termination) (D-2026-10-12-4 addendum).
var (
	guacSessions   = make(map[string]*GuacamoleSession)
	guacSessionsMu sync.Mutex
)

// GuacamoleSession one Guacamole desktop session: a browser WS ↔ guacd TCP two-hop pipe.
// Responsibilities: ticket validation (at handshake) + egress policy + audit + bidirectional byte pipe.
type GuacamoleSession struct {
	ID       string
	UserID   string
	Username string
	Protocol string // rdp / vnc / ssh
	AgentID  string
	Host     string
	Port     int
	// Recording whether this session enabled guacd recording (connect carries recording-*) --
	// collect uses it for a zero-latency skip (unrecorded sessions need not wait on guacd finalize polling)
	Recording bool
	// relay target forwarder (guac_relay.go): guacd dials the relay, the agent dials the real target.
	// Host/Port keep the user's perspective (audit/recording metadata/egress policy semantics); the connect instruction
	// carries the relay address
	relay    *guacRelay
	ClientWS *websocket.Conn
	guacd    net.Conn
	guacdRd  *bufio.Reader // established during the handshake, reused by guacdToWS (select response not lost)
	Created  time.Time

	writeMu sync.Mutex // gorilla WS single writer
	done    chan struct{}
	once    sync.Once
}

// guacEncode encodes one Guacamole instruction: length prefixes + comma-separated arguments + trailing semicolon.
// The format is copied verbatim from guacamole-common-js's Tunnel.sendMessage (see the design risks section
// "chunk/base64 rules copied verbatim from the official Tunnel implementation, do not improvise").
// Example: guacEncode("size", "1024", "768", "96") → "4.size,4.1024,3.768,2.96;"
func guacEncode(opcode string, args ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d.%s", len(opcode), opcode)
	for _, a := range args {
		fmt.Fprintf(&b, ",%d.%s", len(a), a)
	}
	b.WriteByte(';')
	return b.String()
}

// guacConnectArgs assembles the connect instruction arguments: a value sequence aligned position-by-position
// with the argument names declared by guacd's args instruction (unset arguments keep empty placeholders; the first element echoes the protocol version slot).
// connect in the Guacamole protocol is positional -- the sparse name=value form is rejected by real guacd
// with "Client did not return the expected number of arguments"
// (found in real-machine acceptance on guacamole/guacd:1.5.5, 2026-09-30).
// Credentials come from the ticket params (stored by handleTicketCreate) and are never handled by the browser
// a second time (see the design note "why the server puts the arguments into the connect instruction").
func guacConnectArgs(argNames []string, protocol, host string, port int, params map[string]string, width, height int, record bool, recordingName string) []string {
	values := map[string]string{
		"hostname": host,
		"port":     strconv.Itoa(port),
	}
	if v := params["username"]; v != "" {
		values["username"] = v
	}
	if v := params["password"]; v != "" {
		values["password"] = v
	}
	if v := params["domain"]; v != "" {
		values["domain"] = v
	}
	switch protocol {
	case "rdp":
		// Office-scenario acceptance (design risks section): color depth 32, ignore certificates (common for self-signed/intranet).
		// Audio: disable-audio is not passed (guacd enables audio by default); the audio stream is pushed proactively by the server as
		// audio instructions + blob streams, transparently relayed through this gateway's byte pipe (see todo.md M4 D1)
		values["security"] = "any"
		values["ignore-cert"] = "true"
		values["color-depth"] = "32"
		values["create-drive-path"] = "true"
		if width > 0 && height > 0 {
			values["width"] = strconv.Itoa(width)
			values["height"] = strconv.Itoa(height)
		}
	case "vnc":
		// VNC's password is the same-named argument, already mapped uniformly above
		values["color-depth"] = "32"
	case "ssh":
		// guacd ssh plugin (libssh2, docs/remote-access-integration-design.md D2):
		// username/password are already passed uniformly above; the private key goes through the private-key argument.
		// The PEM plaintext must be passed, not base64 -- the settings.h comment saying "encoded as
		// base64" is misleading; the implementation chain guac_user_parse_args_string →
		// guac_common_ssh_key_alloc is strlen+memcpy with zero decoding, so base64 text
		// fed straight into libssh2 PEM_read necessarily fails (real-machine A/B test 2026-09-30:
		// base64 → "Unsupported private key file format", plaintext → both formats
		// authenticated fully, terminal output normal).
		// width/height do not go into connect -- character terminal; dimensions travel via the tunnel-layer size instruction and
		// are converted by guacd into columns/rows using font metrics; domain is an RDP-only concept and is not passed.
		if v := params["private_key"]; v != "" {
			values["private-key"] = v
		}
	}
	// Desktop session recording (design: "guacd session recording comes for free"): recording-path/
	// recording-name point at the guacd container volume (the guacd-recordings volume mount
	// point of deployments/guacd); unset when recording.enabled is off
	if record {
		values["recording-path"] = guacamoleRecordingPath()
		values["recording-name"] = recordingName
		values["create-recording-path"] = "true"
	}
	out := make([]string, 0, len(argNames))
	for _, name := range argNames {
		if strings.HasPrefix(name, "VERSION_") {
			// the protocol version marker at the head of the args list (1.5.0 handshake negotiation), echoed verbatim
			out = append(out, name)
			continue
		}
		out = append(out, values[name]) // unset arguments keep empty placeholders
	}
	return out
}

// guacParseArgNames parses guacd's response to select (the args instruction): returns the list of argument
// names with the opcode stripped; malformed input returns nil (the caller treats it as handshake failure).
func guacParseArgNames(line string) []string {
	s := strings.TrimSuffix(line, ";")
	parts := strings.Split(s, ",")
	if len(parts) < 2 {
		return nil
	}
	names := make([]string, 0, len(parts)-1)
	for _, p := range parts[1:] {
		dot := strings.IndexByte(p, '.')
		if dot < 0 {
			return nil
		}
		names = append(names, p[dot+1:])
	}
	return names
}

// guacdRecordingPathEnv guacd recording directory (M3 D3): the same path serves both as guacd's
// recording-path argument (the path inside guacd) and the server's collection source path -- same-host deployment means the
// same directory; a Docker deployment mounts the same volume at the same path on both sides (the guacd-recordings
// volume mount point of deployments/guacd). Unifying the two views avoids dual-configuration drift.
const guacdRecordingPathEnv = "GUACD_RECORDING_PATH"

// guacamoleRecordingPath the recording directory on the guacd side (overridable via GUACD_RECORDING_PATH).
func guacamoleRecordingPath() string {
	if v := os.Getenv(guacdRecordingPathEnv); v != "" {
		return v
	}
	return "/var/lib/guacamole"
}

// collectGuacRecording moves <sid>.guac from the guacd volume into
// recordingsDir at session end (M3 D2) and backfills metadata. Cross-partition uses copy+remove (not rename);
// a missing source file is silently skipped (guacd did not write it or it was externally cleaned); failures only log and do not block
// the session exit path (the same discipline as .cast's "write failure stops recording but not forwarding").
func (s *Server) collectGuacRecording(gs *GuacamoleSession) {
	// recording not enabled (the connect instruction carries no recording-*): zero-latency skip
	if !gs.Recording {
		return
	}
	src := filepath.Join(guacamoleRecordingPath(), gs.ID+".guac")
	// guacd finalizes the recording file only after TCP close (flush at client destruction):
	// first wait for the file to appear, then wait for the size to stabilize (two identical reads), to avoid copying a truncated file
	var size int64
	stable := false
	for i := 0; i < 10; i++ {
		info, err := os.Stat(src)
		if err == nil && info.Size() == size && size > 0 {
			stable = true
			break
		}
		if err == nil {
			size = info.Size()
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !stable {
		log.Printf("Guacamole: recording %s not finalized by guacd, skip collect", gs.ID)
		return
	}
	info, err := os.Stat(src)
	if err != nil {
		return
	}
	dst := filepath.Join(s.recordingsDir(), gs.ID+".guac")
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		log.Printf("Guacamole: create recordings dir failed: %v", err)
		return
	}
	if err := copyFile(src, dst, 0600); err != nil {
		log.Printf("Guacamole: collect %s failed: %v", gs.ID, err)
		return
	}
	_ = os.Remove(src) // clean the guacd volume right after collection, to prevent volume bloat
	duration := time.Since(gs.Created).Milliseconds()
	if err := s.db.FinishTerminalRecording(gs.ID, duration, info.Size()); err != nil {
		log.Printf("Guacamole: finish recording meta %s failed: %v", gs.ID, err)
	}
	// off-site archiving (does not hold up the session exit path, same as .cast M2 D16)
	s.goBg(func() { s.pushRecordingRemote(gs.ID) })
}

// copyFile cross-partition copy (guacd volume → recordingsDir may be different mount points,
// where os.Rename would fail across devices).
func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

// registerGuacamoleAPI registers the Guacamole tunnel endpoint
func (s *Server) registerGuacamoleAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote/guacamole", s.handleGuacamoleWebSocket)
}

// handleGuacamoleWebSocket the browser ↔ server leg: WS text frames are Guacamole protocol instructions.
//
// Ticket delivery goes through dual channels (the same one-time ticket as terminal/desktop's Sec-WebSocket-Protocol,
// reusing ticket.go):
//   - URL query ?ticket= (preferred): guacamole-common-js's WebSocketTunnel appends
//     the data from client.connect(data) into the URL query and **hardcodes the subprotocol
//     "guacamole"** (new WebSocket(url + "?" + data, "guacamole")), so there is no way to carry the ticket in a custom
//     subprotocol -- this is an upstream implementation constraint, not improvisation;
//   - Sec-WebSocket-Protocol[0] (compatibility slot): with a custom Tunnel or without common-js,
//     the same shape as terminal/desktop can be reused.
//
// The ticket is still a one-time 5-minute ticket, the leakage window is unchanged; the WS path does not go through the generic audit
// (AuditMiddleware skips it) and is covered by the dedicated remote-control audit.
func (s *Server) handleGuacamoleWebSocket(w http.ResponseWriter, r *http.Request) {
	// 1. Ticket: query first, subprotocol as fallback (reuses ticket.go; ValidateTicket consumes it)
	ticketID := r.URL.Query().Get("ticket")
	if ticketID == "" {
		if protocols := r.Header.Values("Sec-WebSocket-Protocol"); len(protocols) > 0 {
			ticketID = protocols[0]
		}
	}
	if ticketID == "" {
		http.Error(w, `{"error":"Missing ticket"}`, http.StatusUnauthorized)
		return
	}
	ticket, ok := s.ticketMgr.ValidateTicket(ticketID)
	if !ok {
		http.Error(w, `{"error":"Invalid or expired ticket"}`, http.StatusUnauthorized)
		return
	}

	agentID := ticket.Params["agent_id"]
	host := ticket.Params["host"]
	portStr := ticket.Params["port"]
	protocolStr := ticket.Params["protocol"]
	width, _ := strconv.Atoi(ticket.Params["width"])
	height, _ := strconv.Atoi(ticket.Params["height"])

	if agentID == "" || host == "" || portStr == "" {
		http.Error(w, `{"error":"Missing connection parameters"}`, http.StatusBadRequest)
		return
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		http.Error(w, `{"error":"Invalid port"}`, http.StatusBadRequest)
		return
	}
	// Guacamole carries the three protocols rdp/vnc/ssh (docs/remote-access-integration-design.md
	// D1); telnet goes through TerminalModal (xterm.js)
	if protocolStr != "rdp" && protocolStr != "vnc" && protocolStr != "ssh" {
		http.Error(w, `{"error":"Unsupported protocol for Guacamole tunnel"}`, http.StatusBadRequest)
		return
	}

	// 2. Egress policy (reuses matchRemoteEgress: allow-list / CIDR / per-agent)
	egressMatch, reason := s.matchRemoteEgress(agentID, host, port)
	if egressMatch == nil {
		s.auditRemoteFailure(ticket.UserID, ticket.Username, r.RemoteAddr, r.UserAgent(),
			&audit.RemoteSessionDetails{
				Protocol: protocolStr,
				AgentID:  agentID,
				Host:     host,
				Port:     port,
				Reason:   reason,
			})
		rejectTargetDenied(w, reason)
		return
	}

	// 3. Dial guacd TCP (the guacd port is not exposed to the browser -- gateway reverse proxy, see design D2)
	sessionID := uuid.New().String()
	guacdConn, err := dialGuacd(guacdAddr(), guacdDialTimeout)
	if err != nil {
		log.Printf("Guacamole: dial guacd %s failed: %v", guacdAddr(), err)
		s.auditRemoteFailure(ticket.UserID, ticket.Username, r.RemoteAddr, r.UserAgent(),
			&audit.RemoteSessionDetails{
				Protocol: protocolStr,
				AgentID:  agentID,
				Host:     host,
				Port:     port,
				Egress:   egressMatch.summary(),
				Reason:   "guacd unreachable",
			})
		http.Error(w, `{"error":"Guacamole daemon unavailable"}`, http.StatusBadGateway)
		return
	}

	// 3.5 Target forwarder: guacd dials the relay address the Server holds on that network path; the byte stream travels over the agent WS channel to the agent,
	// which dials the real target (architecture: the agent is the sole landing point in the target intranet; guacd does not dial
	// directly -- design correction 2026-10-02). By default it binds to the local IP chosen by the Server→guacd TCP route;
	// GUAC_RELAY_BIND_ADDR / GUAC_RELAY_HOST override it for split-network or NAT scenarios.
	relay, relayAddr, err := startGuacRelayForGuacd(agentID, guacRelayPrefix+sessionID,
		net.JoinHostPort(host, portStr), s.SendToAgent, guacdConn.LocalAddr())
	if err != nil {
		log.Printf("Guacamole: start target relay failed: %v", err)
		s.auditRemoteFailure(ticket.UserID, ticket.Username, r.RemoteAddr, r.UserAgent(),
			&audit.RemoteSessionDetails{
				Protocol: protocolStr,
				AgentID:  agentID,
				Host:     host,
				Port:     port,
				Egress:   egressMatch.summary(),
				Reason:   "target relay unavailable",
			})
		_ = guacdConn.Close()
		http.Error(w, `{"error":"Agent relay unavailable"}`, http.StatusBadGateway)
		return
	}

	// 4. Upgrade to WS. One of the subprotocols must be echoed: per RFC 6455, when the server selects none of the
	// offered ones the browser immediately judges the handshake failed (1006 disconnect). common-js's
	// WebSocketTunnel hardcodes offering "guacamole"; a custom Tunnel that passes the ticket as the
	// subprotocol must have the ticket echoed back (real-machine acceptance found no echo by default, 2026-09-30).
	up := websocket.Upgrader{
		CheckOrigin:     isOriginAllowed,
		ReadBufferSize:  guacamoleReadBuf,
		WriteBufferSize: guacamoleReadBuf,
		Subprotocols:    []string{"guacamole"},
	}
	if ticketID != "guacamole" {
		up.Subprotocols = append(up.Subprotocols, ticketID)
	}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("Guacamole WebSocket upgrade failed: %v", err)
		_ = guacdConn.Close()
		relay.Close()
		return
	}

	session := &GuacamoleSession{
		ID:       sessionID,
		UserID:   ticket.UserID,
		Username: ticket.Username,
		Protocol: protocolStr,
		AgentID:  agentID,
		Host:     host,
		Port:     port,
		relay:    relay,
		ClientWS: conn,
		guacd:    guacdConn,
		Created:  time.Now(),
		done:     make(chan struct{}),
	}

	// Session ledger registration (D-2026-10-12-4): the guacamole session ID shares its origin with the control plane,
	// so ledger state (pending→connected→closed/failed) aligns with the live session lifecycle.
	s.remoteSessions.Register(sessionID, ticket.UserID, ticket.Username, RemoteSessionRequest{
		AgentID:  agentID,
		Protocol: protocol.RemoteProtocol(protocolStr),
		Host:     host,
		Port:     port,
	})
	guacSessionsMu.Lock()
	guacSessions[sessionID] = session
	guacSessionsMu.Unlock()

	// 5a. The tunnel UUID is sent to the browser first (an INTERNAL_DATA single-element instruction, i.e.
	// Guacamole.Tunnel.INTERNAL_DATA_OPCODE with an empty opcode): if common-js's first instruction
	// is a single-element internal instruction it calls setUUID, otherwise it only sets OPEN (uuid stays null).
	// This is the tunnel layer (browser↔gateway), it does not reach guacd.
	session.writeWS([]byte(guacEncode("", sessionID)))

	// 5b. Handshake (Guacamole protocol, the select/size/connect sequence at design line 91):
	// select → guacd replies with the argument list → size + media capability declarations + connect.
	// Empty audio/video declarations = not enabled (audio deferred to phase two, see the design risks section); image must be declared:
	// in the official architecture the guacd handshake is completed by the server (Java webapp) on the client's behalf, always declaring
	// image/png -- if it is not declared, on the guacd side user->info.image_mimetypes is NULL, and rendering
	// hits a null pointer dereference walking that array in guac_user_supports_webp, so the guacd child process directly
	// segfaults (the first frame renders, but any input triggering a new-glyph img stream breaks it; same for VNC/RDP).
	// Reproduced on both guacamole/guacd 1.5.5 and 1.6.0 (located in real-machine acceptance, 2026-09-30).
	hsReader := bufio.NewReaderSize(guacdConn, guacamoleReadBuf)
	if _, err := guacdConn.Write([]byte(guacEncode("select", protocolStr))); err != nil {
		log.Printf("Guacamole: select write failed: %v", err)
		s.failGuacamoleSession(session)
		s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusFailed, "select write failed")
		return
	}
	// Read guacd's select response: the args argument-name list. connect must align with this list
	// position-by-position (including the VERSION version slot) -- parse out the names, then assemble the values by position
	// (real-machine acceptance found the sparse form rejected by real guacd, 2026-09-30).
	// Set a read deadline: ReadString must not block forever when guacd stalls/hangs (G5).
	if err := guacdConn.SetReadDeadline(time.Now().Add(guacdHandshakeTimeout)); err != nil {
		log.Printf("Guacamole: set handshake read deadline failed: %v", err)
		s.failGuacamoleSession(session)
		s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusFailed, "set handshake deadline failed")
		return
	}
	argsLine, err := hsReader.ReadString(';')
	if err != nil {
		log.Printf("Guacamole: read select response failed: %v", err)
		s.failGuacamoleSession(session)
		s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusFailed, "read select response failed")
		return
	}
	// Handshake read succeeded, clear the read deadline: the guacdToWS pump unblocks on session close; no silent
	// read timeout is set (avoiding false disconnects on slow frames/long connections).
	_ = guacdConn.SetReadDeadline(time.Time{})
	argNames := guacParseArgNames(argsLine)
	if len(argNames) == 0 {
		log.Printf("Guacamole: guacd args response malformed: %q", argsLine)
		s.failGuacamoleSession(session)
		s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusFailed, "malformed args response")
		return
	}
	if width <= 0 {
		width = 1280
	}
	if height <= 0 {
		height = 800
	}
	// recording-name uses the session ID (traceable to the audit's Session field) + the .guac suffix:
	// guacd uses recording-name verbatim as the file name (no suffix appended); without a suffix
	// collectGuacRecording's Stat on <sid>.guac never succeeds (found in real-machine acceptance
	// 2026-09-30: rec/ was full of suffix-less orphan files and the recording page stayed empty)
	recording := s.recordingEnabled()
	session.Recording = recording
	// SSH key auto-fetch: when the ticket carries neither private_key nor password, ask the agent
	// for the default key as a fallback (gating details in applySSHDefaultKey)
	if protocolStr == "ssh" {
		s.applySSHDefaultKey(ticket.Params, agentID, host)
	}

	// connect's hostname/port use the relay address (guacd dials loopback, the real target is dialed by the agent);
	// credential arguments such as username/password/private-key keep their semantics unchanged
	relayHost, relayPortStr, err := net.SplitHostPort(relayAddr)
	if err != nil {
		log.Printf("Guacamole: relay addr malformed %q: %v", relayAddr, err)
		s.failGuacamoleSession(session)
		s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusFailed, "relay addr malformed")
		return
	}
	relayPort, _ := strconv.Atoi(relayPortStr)
	connectArgs := guacConnectArgs(argNames, protocolStr, relayHost, relayPort, ticket.Params, width, height,
		recording, sessionID+".guac")
	handshake := guacEncode("size", strconv.Itoa(width), strconv.Itoa(height), "96") +
		// The audio declaration must match the browser-side RawAudioPlayer.getSupportedTypes()
		// (audio/L8 + audio/L16 raw PCM): guacd pushes audio instructions + blob streams only to clients that
		// declared support (real-machine A/B test 2026-11-01: empty declaration → guacd sends not one
		// audio at all; declaring L16 → audio,<idx>,audio/L16 arrives immediately). The gateway is a
		// byte pipe and does not parse the browser-side handshake, so the browser's capability declaration never reaches guacd; it can only
		// be declared here on its behalf. The root cause of "mute button not working" on desktops without an audio stream is this very line declaring empty.
		guacEncode("audio", "audio/L8", "audio/L16") +
		guacEncode("video") + // empty = video not enabled
		guacEncode("image", "image/png") + // must be declared, see the 5b comment above (root cause of the guacd segfault)
		guacEncode("connect", connectArgs...)
	if _, err := guacdConn.Write([]byte(handshake)); err != nil {
		log.Printf("Guacamole: handshake write failed: %v", err)
		s.failGuacamoleSession(session)
		s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusFailed, "handshake write failed")
		return
	}
	session.guacdRd = hsReader

	// 5c. Recording metadata registration (M3 D2): register as soon as the session starts (Format=guac), keeping the
	// same semantics as .cast's "in-progress sessions are listed too"; the file is written by guacd and collected at session end
	if s.recordingEnabled() {
		if err := s.db.CreateTerminalRecording(&storage.TerminalRecording{
			SessionID: sessionID,
			Username:  ticket.Username,
			AgentID:   agentID,
			Host:      host,
			Port:      port,
			Protocol:  protocolStr,
			Format:    "guac",
			StartedAt: time.Now(),
		}); err != nil {
			log.Printf("Guacamole: create recording meta %s failed: %v", sessionID, err)
		}
	}

	// 6. Audit start (reuses auditRemoteStart; no password -- the connect argument
	// password does not go into audit details)
	s.auditRemoteStart(audit.ActionRemoteStart, ticket.UserID, ticket.Username,
		r.RemoteAddr, r.UserAgent(),
		&audit.RemoteSessionDetails{
			Protocol: protocolStr,
			AgentID:  agentID,
			Host:     host,
			Port:     port,
			Session:  sessionID,
			Egress:   egressMatch.summary(),
		})

	// Ledger state advance: pending → connected (handshake complete, audit recorded)
	_ = s.remoteSessions.UpdateStatus(sessionID, RemoteSessionStatusConnected, "")

	log.Printf("Guacamole session created: %s -> %s:%d (%s)", sessionID, host, port, protocolStr)

	// 7. Bidirectional byte pipe: instruction content is not parsed (design risks section -- the protocol is private,
	// the Go gateway is only a byte pipe; encoding/decoding is done by common-js and guacd)
	go session.guacdToWS()
	session.wsToGuacd()

	// 8. Either side disconnects → close + audit end
	s.closeGuacamoleSession(session)
}

// sshDefaultKeyLookup queries the agent's default SSH key. A package-level var only so tests can inject
// (same convention as wsRegistryLookup); the production path always calls the ssh.getDefaultKey RPC.
var sshDefaultKeyLookup = func(s *Server, agentID string) (pem, username string, err error) {
	resp, err := s.CallAgent(agentID, "ssh.getDefaultKey", nil)
	if err != nil {
		return "", "", err
	}
	key, ok := resp.Payload["data"].(map[string]interface{})
	if !ok {
		return "", "", nil
	}
	pem, _ = key["privateKey"].(string)
	username, _ = key["username"].(string)
	return pem, username, nil
}

// applySSHDefaultKey gating for SSH key auto-fetch: only when the ticket carries **neither private_key nor
// password** does it ask the agent for the default key as a fallback. Checking emptiness only on private_key
// would hijack password authentication into public-key authentication -- when both arguments coexist guacd/libssh2 prefers the public key,
// and the agent key is not necessarily in the target's authorized_keys, so sessions with an explicit password simply fail to start
// (the root cause of the 2026-10-02 regression where acceptance probes S1/S5-S9 all failed). Explicit credentials (password or key)
// are always passed through verbatim.
func (s *Server) applySSHDefaultKey(params map[string]string, agentID, host string) {
	if params["private_key"] != "" || params["password"] != "" {
		return
	}
	pem, username, err := sshDefaultKeyLookup(s, agentID)
	if err != nil {
		log.Printf("Guacamole: failed to get agent SSH key: %v", err)
		return
	}
	if pem != "" {
		params["private_key"] = pem
		log.Printf("Guacamole: using agent default SSH key for %s", host)
	}
	if username != "" && params["username"] == "" {
		params["username"] = username
	}
}

// wsToGuacd browser → guacd: WS text frame contents are written straight to TCP.
// Tunnel-internal control instructions (empty opcode = Guacamole.Tunnel.INTERNAL_DATA_OPCODE) terminate
// here: common-js's WebSocketTunnel periodically sends a ping (sendPing) and expects the server to
// "respond with an identical ping"; without the echo, receiveTimeout (15s) judges an upstream timeout
// and closes the tunnel, while unstableThreshold (1.5s) judges the connection unstable. guacd does not understand this layer's instructions; never forward them.
func (gs *GuacamoleSession) wsToGuacd() {
	defer close(gs.done)
	for {
		_, data, err := gs.ClientWS.ReadMessage()
		if err != nil {
			return
		}
		if guacIsInternal(data) {
			// echoed verbatim (identical ping); other internal instructions like uuid are ignored by the client itself
			gs.writeWS(data)
			continue
		}
		if _, err := gs.guacd.Write(data); err != nil {
			return
		}
	}
}

// guacIsInternal determines whether an instruction is a tunnel-internal control instruction (opcode length 0).
// It reads only the first segment's length prefix and does not parse argument content -- the protocol is private, the gateway does not improvise (design
// risks section "copy the official Tunnel verbatim").
func guacIsInternal(frame []byte) bool {
	dot := indexByte(frame, '.')
	if dot <= 0 {
		return false
	}
	n := 0
	for i := 0; i < dot; i++ {
		c := frame[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n == 0
}

// guacdToWS guacd → browser: split on Guacamole instruction boundaries (trailing semicolon), then
// write WS text frames. The split only recognizes boundaries (semicolons), it does not parse argument content.
func (gs *GuacamoleSession) guacdToWS() {
	// guacdRd is established during the handshake (used to consume the select response), always non-nil
	reader := gs.guacdRd
	var pending []byte
	buf := make([]byte, 32*1024)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			// Instructions end with ';'; deliver them one by one split on boundaries (ensuring common-js's
			// Tunnel receives one complete instruction per frame)
			for {
				idx := indexByte(pending, ';')
				if idx < 0 {
					break
				}
				frame := pending[:idx+1]
				pending = pending[idx+1:]
				gs.writeWS(frame)
			}
		}
		if err != nil {
			if err != io.EOF {
				log.Printf("Guacamole: read from guacd failed: %v", err)
			}
			return
		}
	}
}

// writeWS thread-safe write of a WS text frame
func (gs *GuacamoleSession) writeWS(payload []byte) {
	gs.writeMu.Lock()
	defer gs.writeMu.Unlock()
	_ = gs.ClientWS.WriteMessage(websocket.TextMessage, payload)
}

// indexByte finds the first occurrence of the byte in the slice (avoiding strings conversion overhead)
func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// failGuacamoleSession handshake-failure cleanup (S5): only closes the connection and removes it from the live session index,
// does not change ledger state (failed was already recorded by the caller's UpdateStatus), and does not trigger recording collection/
// audit end. Shares once with closeGuacamoleSession, avoiding duplicate cleanup when the normal close path runs
// after a handshake failure.
func (s *Server) failGuacamoleSession(gs *GuacamoleSession) {
	gs.once.Do(func() {
		gs.ClientWS.Close()
		_ = gs.guacd.Close()
		if gs.relay != nil {
			gs.relay.Close()
		}
		log.Printf("Guacamole handshake failed session cleaned: %s", gs.ID)
		guacSessionsMu.Lock()
		delete(guacSessions, gs.ID)
		guacSessionsMu.Unlock()
	})
}

// closeGuacamoleSession idempotent close: WS + guacd TCP + audit end
func (s *Server) closeGuacamoleSession(gs *GuacamoleSession) {
	gs.once.Do(func() {
		gs.ClientWS.Close()
		_ = gs.guacd.Close()
		if gs.relay != nil {
			gs.relay.Close() // tear down the relay + notify the agent to tear down the target connection
		}
		log.Printf("Guacamole session closed: %s", gs.ID)

		// Ledger closure: closed is the terminal state + removed from the live session index (D-2026-10-12-4)
		_ = s.remoteSessions.UpdateStatus(gs.ID, RemoteSessionStatusClosed, "")
		guacSessionsMu.Lock()
		delete(guacSessions, gs.ID)
		guacSessionsMu.Unlock()

		// M3 D2: collect the .guac in the guacd volume → recordingsDir (before the audit,
		// file and metadata backfilled at the same moment; failures only log and do not block the audit exit)
		s.collectGuacRecording(gs)

		// Audit end (includes duration; no password)
		s.auditRemoteEnd(gs.UserID, gs.Username, "", "",
			&audit.RemoteSessionDetails{
				Protocol: gs.Protocol,
				AgentID:  gs.AgentID,
				Host:     gs.Host,
				Port:     gs.Port,
				Session:  gs.ID,
				Duration: time.Since(gs.Created).String(),
			})
	})
}
