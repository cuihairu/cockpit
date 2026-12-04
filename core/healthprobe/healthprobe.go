// Package healthprobe probe primitives (agent-core ① common capability layer): HTTP/TCP probe
// Checker. It answers only "did this probe succeed" -- threshold state machines / self-healing policy / event loop stay
// with the caller (core owns no business policy). Platform-typed probes such as systemd are not here (platform differences
// belong to core/platform, execution primitives belong to the caller).
package healthprobe

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
)

// bodyDrain lets the http probe read a small amount of body before closing (connection reuse + avoids RST noise)
const bodyDrain = 4 << 10

// Checker executes one probe: a non-nil err means failure (the caller summarizes the reason)
type Checker interface {
	Check(ctx context.Context) error
}

// HTTPChecker is the http probe: GET target, status code exactly equals expectStatus (the key
// to hung-process detection -- when the process is alive but the tunnel is dead it is non-200)
type HTTPChecker struct {
	URL          string
	ExpectStatus int          // 0 is treated as 200
	Client       *http.Client // nil uses http.DefaultClient (a test/assembly injection point)
}

// Check performs one http probe
func (c HTTPChecker) Check(ctx context.Context) error {
	if c.ExpectStatus == 0 {
		c.ExpectStatus = http.StatusOK
	}
	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, bodyDrain))
	if resp.StatusCode != c.ExpectStatus {
		return fmt.Errorf("HTTP %d (expect %d)", resp.StatusCode, c.ExpectStatus)
	}
	return nil
}

// TCPChecker is the tcp probe: a successful DialContext means alive (the "the process is still listening" class)
type TCPChecker struct {
	Addr   string
	Dialer *net.Dialer // nil uses a zero value each time (same as the existing semantics of building a new Dialer per call)
}

// Check performs one tcp probe
func (c TCPChecker) Check(ctx context.Context) error {
	d := c.Dialer
	if d == nil {
		d = &net.Dialer{}
	}
	conn, err := d.DialContext(ctx, "tcp", c.Addr)
	if err != nil {
		return err
	}
	return conn.Close()
}
