package proxy

import (
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// sshStream adapts an ssh.Session's stdin/stdout to io.ReadWriteCloser,
// so the SSH session and a bare TCP connection share AgentTargetConn's forwarding pipe.
// stderr is merged into stdout (after PTY allocation the shell mixes them anyway).
type sshStream struct {
	stdin  io.WriteCloser
	stdout io.Reader
	closer io.Closer
}

func (s *sshStream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *sshStream) Write(p []byte) (int, error) { return s.stdin.Write(p) }

func (s *sshStream) Close() error {
	// closing stdin lets the remote shell see EOF; closer closes the whole SSH session/connection
	_ = s.stdin.Close()
	return s.closer.Close()
}

// SSHSession a single SSH terminal session: Dial → authenticate → PTY → Shell.
type SSHSession struct {
	client *ssh.Client
	sess   *ssh.Session
	stream *sshStream
	rows   int
	cols   int
	mu     sync.Mutex
	closed bool
}

// tofuHostKeys the TOFU (trust on first use) host key registry: target -> SHA256 fingerprint.
// The fingerprint is recorded on first connect, and subsequent connections with a
// mismatched fingerprint are rejected and reported (man-in-the-middle defense). This is in-process agent memory, re-registered after restart; persisting known_hosts is left for later.
var (
	tofuHostKeysMu sync.RWMutex
	tofuHostKeys   = map[string]string{}
)

// tofuHostKeyCallback records the host key fingerprint on first connection, rejects on change.
func tofuHostKeyCallback(hostname string, _ net.Addr, key ssh.PublicKey) error {
	fp := ssh.FingerprintSHA256(key)
	tofuHostKeysMu.Lock()
	defer tofuHostKeysMu.Unlock()
	if known, ok := tofuHostKeys[hostname]; ok {
		if known != fp {
			return fmt.Errorf("SSH host key for %s has changed (was %s, now %s); possible man-in-the-middle",
				hostname, known, fp)
		}
		return nil
	}
	tofuHostKeys[hostname] = fp
	return nil
}

// ResetTOFUHostKeys clears the TOFU registry (for testing).
func ResetTOFUHostKeys() {
	tofuHostKeysMu.Lock()
	tofuHostKeys = map[string]string{}
	tofuHostKeysMu.Unlock()
}

// stdinPipeFn the StdinPipe call site. The var indirection (not inlined) is only to let tests inject a failure branch —
// x/crypto/ssh's StdinPipe failure conditions (s.started / Stdin already set) cannot
// hold under the NewSSHSession call sequence, so the defensive error path cannot be
// triggered by a black-box test; production behavior is unchanged (always calls s.StdinPipe()).
var stdinPipeFn = func(s *ssh.Session) (io.WriteCloser, error) {
	return s.StdinPipe()
}

// NewSSHSession establishes an SSH terminal session.
// target looks like "host:22"; authentication: PrivateKey (PEM) first, then Password,
// and if neither is given the default private keys under keyDir are auto-loaded
// (id_ed25519/id_rsa, etc.); rows/cols are the initial PTY size (<=0 falls back to 24x80).
func NewSSHSession(target, username, password, privateKey, keyDir string, rows, cols int) (*SSHSession, error) {
	var auths []ssh.AuthMethod
	if privateKey != "" {
		signer, err := ssh.ParsePrivateKey([]byte(privateKey))
		if err != nil {
			return nil, fmt.Errorf("parse private key: %w", err)
		}
		auths = append(auths, ssh.PublicKeys(signer))
	}
	if password != "" {
		auths = append(auths, ssh.Password(password))
	}
	// when explicit credentials are insufficient, try loading the default SSH keys
	if len(auths) == 0 {
		defaultKeys, err := LoadDefaultSSHKeys(keyDir)
		if err == nil && len(defaultKeys) > 0 {
			auths = append(auths, defaultKeys...)
		}
	}
	if len(auths) == 0 {
		return nil, fmt.Errorf("SSH requires password or private key (none provided and no default keys found in %s)", keyDir)
	}
	if username == "" {
		return nil, fmt.Errorf("SSH username is required")
	}

	if rows <= 0 {
		rows = 24
	}
	if cols <= 0 {
		cols = 80
	}

	config := &ssh.ClientConfig{
		User:            username,
		Auth:            auths,
		HostKeyCallback: tofuHostKeyCallback,
		Timeout:         10 * time.Second,
	}

	client, err := ssh.Dial("tcp", target, config)
	if err != nil {
		return nil, fmt.Errorf("SSH connect to %s failed: %w", target, err)
	}

	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("SSH new session failed: %w", err)
	}

	// PTY allocation: only then does the remote shell show prompts / line editing / full-screen programs (vim, top)
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return nil, fmt.Errorf("SSH request PTY failed: %w", err)
	}

	stdin, err := stdinPipeFn(sess)
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return nil, fmt.Errorf("SSH stdin pipe failed: %w", err)
	}

	// stdout/stderr merged into the same pipe: under PTY the remote already mixes streams,
	// and io.Pipe's Write is internally locked, so multiple goroutines writing is safe.
	outR, outW := io.Pipe()
	sess.Stdout = outW
	sess.Stderr = outW

	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return nil, fmt.Errorf("SSH start shell failed: %w", err)
	}

	// Wait blocks until the session ends; afterwards outW is closed so readFromTarget sees EOF
	go func() {
		_ = sess.Wait()
		_ = outW.Close()
	}()

	return &SSHSession{
		client: client,
		sess:   sess,
		stream: &sshStream{stdin: stdin, stdout: outR, closer: client},
		rows:   rows,
		cols:   cols,
	}, nil
}

// Stream adapts into a bidirectional io.ReadWriteCloser stream (connects to the proxy forwarding pipe).
func (s *SSHSession) Stream() io.ReadWriteCloser { return s.stream }

// WindowChange adjusts the PTY size (triggered when the browser window changes).
func (s *SSHSession) WindowChange(rows, cols int) error {
	if rows <= 0 || cols <= 0 {
		return fmt.Errorf("invalid terminal size %dx%d", cols, rows)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.sess == nil {
		return fmt.Errorf("SSH session closed")
	}
	s.rows, s.cols = rows, cols
	return s.sess.WindowChange(rows, cols)
}

// Close closes the session and the underlying connection (idempotent; nil fields are safe).
func (s *SSHSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	sess, client := s.sess, s.client
	s.mu.Unlock()

	var err error
	if sess != nil {
		err = sess.Close()
	}
	if client != nil {
		if cerr := client.Close(); err == nil {
			err = cerr
		}
	}
	return err
}
