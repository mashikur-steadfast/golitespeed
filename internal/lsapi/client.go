package lsapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"

	"golitespeed/internal/php"
)

// LSAPI v1 protocol constants from php-src/sapi/litespeed/lsapidef.h.
const (
	lsapiMagic0 = 'L'
	lsapiMagic1 = 'S'

	pktBeginRequest  = 1
	pktRespHeader    = 3
	pktRespStream    = 4
	pktRespEnd       = 5
	pktStderrStream  = 6
	pktReqReceived   = 7
	pktConnClose     = 8
	pktInternalError = 9

	flagLittleEndian = 0
	packetHeaderSize = 8
	maxHeaderSize    = 256 * 1024
	readBufferSize   = 32 * 1024 // Hold a full 16 KiB stream frame plus adjacent framing.
	maxPooledPacket  = 16 * 1024
)

var poolWaitTimers sync.Pool
var errPoolClosed = errors.New("lsapi socket pool closed")

// Client implements php.Backend using the LiteSpeed LSAPI binary protocol.
type Client struct {
	poolSize     int
	socketLimits map[string]int
	timeout      time.Duration

	mu    sync.Mutex // Serializes pool creation with Close.
	pools sync.Map   // socket address -> *socketPool
}

// NewClient creates an LSAPI client with up to poolSize connections per socket.
// Match poolSize to the number of lsphp workers that can serve that socket.
func NewClient(poolSize int, timeout time.Duration) *Client {
	return NewClientWithSocketLimits(poolSize, timeout, nil)
}

// NewClientWithSocketLimits caps each socket's pool at its configured worker
// count. A persistent LSAPI connection occupies a worker even when idle.
func NewClientWithSocketLimits(poolSize int, timeout time.Duration, limits map[string]int) *Client {
	if poolSize <= 0 {
		poolSize = 32
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{poolSize: poolSize, timeout: timeout, socketLimits: maps.Clone(limits)}
}

type socketPool struct {
	address string
	network string
	limit   int
	ready   chan struct{}
	done    chan struct{}

	mu      sync.Mutex
	idle    []*backendConn // LIFO: favor the connections and workers used most recently.
	open    int            // Idle connections, active leases, and in-flight dials.
	waiters int
	closed  bool
}

type backendConn struct {
	net.Conn
	reader   *bufio.Reader
	packet   []byte
	buffers  [2][]byte
	writev   net.Buffers
	deadline time.Time
}

func (c *Client) getPool(socket string) *socketPool {
	if p, ok := c.pools.Load(socket); ok {
		return p.(*socketPool)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.pools.Load(socket); ok {
		return p.(*socketPool)
	}
	network := "unix"
	if strings.Contains(socket, ":") && !strings.HasPrefix(socket, "/") {
		network = "tcp"
	}
	limit := c.poolSize
	if workers := c.socketLimits[socket]; workers > 0 && workers < limit {
		limit = workers
	}
	p := &socketPool{
		address: socket,
		network: network,
		limit:   limit,
		ready:   make(chan struct{}, 1),
		done:    make(chan struct{}),
		idle:    make([]*backendConn, 0, limit),
	}
	c.pools.Store(socket, p)
	return p
}

func (p *socketPool) acquire(ctx context.Context, deadline time.Time) (*backendConn, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	p.mu.Lock()
	var timer *time.Timer
	for !p.closed && len(p.idle) == 0 && p.open == p.limit {
		p.waiters++
		p.mu.Unlock()
		if timer == nil {
			timer, _ = poolWaitTimers.Get().(*time.Timer)
			if timer == nil {
				timer = time.NewTimer(time.Until(deadline))
			} else {
				timer.Reset(time.Until(deadline))
			}
			defer putPoolWaitTimer(timer)
		}
		var err error
		select {
		case <-p.ready:
			err = ctx.Err()
		case <-p.done:
			err = errPoolClosed
		case <-ctx.Done():
			err = ctx.Err()
		case <-timer.C:
			err = context.DeadlineExceeded
		}
		p.mu.Lock()
		p.waiters--
		if err != nil {
			p.signalLocked()
			p.mu.Unlock()
			return nil, false, err
		}
	}
	if p.closed {
		p.mu.Unlock()
		return nil, false, errPoolClosed
	}
	if n := len(p.idle); n != 0 {
		conn := p.idle[n-1]
		p.idle[n-1] = nil
		p.idle = p.idle[:n-1]
		p.signalLocked()
		p.mu.Unlock()
		return conn, true, nil
	}
	p.open++
	p.signalLocked()
	p.mu.Unlock()

	conn, err := p.dial(ctx, deadline)
	if err != nil {
		p.release(nil, false)
	}
	return conn, false, err
}

func putPoolWaitTimer(timer *time.Timer) {
	timer.Stop()
	poolWaitTimers.Put(timer)
}

func (p *socketPool) signalLocked() {
	if !p.closed && p.waiters != 0 && (len(p.idle) != 0 || p.open < p.limit) {
		select {
		case p.ready <- struct{}{}:
		default:
		}
	}
}

func (p *socketPool) dial(ctx context.Context, deadline time.Time) (*backendConn, error) {
	d := net.Dialer{Timeout: 5 * time.Second, Deadline: deadline}
	conn, err := d.DialContext(ctx, p.network, p.address)
	if err != nil {
		return nil, err
	}
	return &backendConn{
		Conn:   conn,
		reader: bufio.NewReaderSize(conn, readBufferSize),
	}, nil
}

func (p *socketPool) release(conn *backendConn, reusable bool) {
	if !reusable && conn != nil {
		_ = conn.Close()
		conn = nil
	}
	p.mu.Lock()
	if conn != nil && !p.closed {
		p.idle = append(p.idle, conn)
		conn = nil
	} else {
		p.open--
	}
	p.signalLocked()
	p.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// Close closes idle LSAPI connections. Connections in use are closed on return.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pools.Range(func(_, value any) bool {
		p := value.(*socketPool)
		p.mu.Lock()
		p.closed = true
		close(p.done)
		idle := p.idle
		p.idle = nil
		p.open -= len(idle)
		p.mu.Unlock()
		for _, conn := range idle {
			_ = conn.Close()
		}
		return true
	})
	c.pools.Clear()
	return nil
}

// Execute sends an LSAPI request to lsphp and writes the response to w.
func (c *Client) Execute(ctx context.Context, w http.ResponseWriter, req php.Request) error {
	if req.Socket == "" {
		return errors.New("no lsphp socket configured")
	}

	var body []byte
	if req.HTTPRequest.Body != nil && req.HTTPRequest.Body != http.NoBody {
		var err error
		body, err = io.ReadAll(io.LimitReader(req.HTTPRequest.Body, 16*1024*1024))
		if err != nil {
			return fmt.Errorf("read request body: %w", err)
		}
	}

	headers := w.Header()
	return c.execute(ctx, req.Socket, req.HTTPRequest.Method, body, func(buf []byte) ([]byte, error) {
		return buildRequestPacket(buf, req, len(body))
	}, responseSink{
		addHeader: func(key, value []byte) { headers.Add(string(key), string(value)) },
		setStatus: w.WriteHeader,
		writeBody: func(b []byte) error {
			_, err := w.Write(b)
			return err
		},
	})
}

type responseSink struct {
	addHeader func(key, value []byte)
	setStatus func(int)
	writeBody func([]byte) error
}

func (c *Client) execute(ctx context.Context, socket, method string, body []byte, build func([]byte) ([]byte, error), dst responseSink) error {
	deadline := time.Now().Add(c.timeout)
	// Frequent leases can share the existing poller deadline. Bound the
	// early expiry to a small fraction of the configured timeout, and use
	// exact deadlines for short timeouts and caller-supplied deadlines.
	var slack time.Duration
	if d, ok := ctx.Deadline(); ok {
		if d.Before(deadline) {
			deadline = d
		}
	} else if c.timeout > time.Second {
		slack = min(c.timeout/64, time.Second)
	}

	p := c.getPool(socket)
	conn, reused, err := p.acquire(ctx, deadline)
	if err != nil {
		return fmt.Errorf("acquire lsphp %s: %w", socket, err)
	}

	pkt, err := build(conn.packet)
	conn.keepPacket(pkt)
	if err != nil {
		p.release(conn, true) // Packet construction doesn't touch the socket.
		return err
	}

	replaySafe := method == http.MethodGet || method == http.MethodHead
	reusable, retry, err := conn.exchange(deadline, slack, pkt, body, replaySafe, dst)
	if err != nil && reused && retry {
		// Keep the lease while replacing a stale socket; don't compete with queued requests.
		_ = conn.Close()
		conn, err = p.dial(ctx, deadline)
		if err != nil {
			p.release(conn, false)
			return fmt.Errorf("dial lsphp %s: %w", socket, err)
		}
		conn.keepPacket(pkt)
		reusable, _, err = conn.exchange(deadline, slack, pkt, body, replaySafe, dst)
	}
	p.release(conn, reusable)
	return err
}

func (c *backendConn) keepPacket(pkt []byte) {
	if cap(pkt) > maxPooledPacket {
		c.packet = nil
	} else {
		c.packet = pkt[:0]
	}
}

func (c *backendConn) writeRequest(pkt, body []byte) (int64, error) {
	if len(body) == 0 {
		n, err := c.Write(pkt)
		return int64(n), err
	}
	// Send the request metadata and body in one writev without copying the body.
	c.buffers[0], c.buffers[1] = pkt, body
	c.writev = c.buffers[:]
	n, err := c.writev.WriteTo(c.Conn)
	clear(c.buffers[:])
	c.writev = nil
	return n, err
}

func (c *backendConn) exchange(deadline time.Time, slack time.Duration, pkt, body []byte, replaySafe bool, dst responseSink) (reusable, retry bool, err error) {
	if diff := deadline.Sub(c.deadline); diff < 0 || diff > slack {
		if err := c.SetDeadline(deadline); err != nil {
			return false, true, fmt.Errorf("set lsapi deadline: %w", err)
		}
		c.deadline = deadline
	}
	n, err := c.writeRequest(pkt, body)
	if err != nil {
		return false, n == 0, fmt.Errorf("write lsapi request: %w", err)
	}

	r := c.reader
	status, seenResponse, wroteHeader := http.StatusOK, false, false
	for {
		kind, size, little, err := readPacketHeader(r)
		if err != nil {
			// A peer may retire an idle worker after we've written the request but
			// before reading anything. Only replay GET/HEAD in that ambiguous case.
			retry = replaySafe && !seenResponse && (errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET))
			return false, retry, err
		}
		switch kind {
		case pktRespEnd:
			if size != 0 {
				return false, false, errors.New("unexpected lsapi response-end payload")
			}
			if !wroteHeader {
				dst.setStatus(status)
			}
			// lsphp may append a connection-close notification after RESP_END.
			return r.Buffered() == 0, false, nil
		case pktRespHeader:
			status, err = readResponseHeaders(r, size, little, dst.addHeader)
		case pktRespStream:
			if !wroteHeader {
				dst.setStatus(status)
				wroteHeader = true
			}
			err = readResponseBody(r, size, dst.writeBody)
		case pktStderrStream, pktReqReceived:
			_, err = r.Discard(size)
		case pktConnClose:
			return false, size == 0 && !seenResponse, errors.New("lsapi peer closed connection")
		case pktInternalError:
			return false, false, errors.New("lsapi internal error")
		default:
			return false, false, fmt.Errorf("unexpected lsapi packet type: %d", kind)
		}
		if err != nil {
			return false, false, fmt.Errorf("read lsapi response: %w", err)
		}
		seenResponse = true
	}
}

func readPacketHeader(r *bufio.Reader) (kind byte, size int, little bool, err error) {
	hdr, err := r.Peek(packetHeaderSize)
	if err != nil {
		if len(hdr) != 0 && err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, 0, false, fmt.Errorf("read lsapi header: %w", err)
	}
	if hdr[0] != lsapiMagic0 || hdr[1] != lsapiMagic1 {
		return 0, 0, false, fmt.Errorf("invalid lsapi magic: %x %x", hdr[0], hdr[1])
	}
	kind, little = hdr[2], hdr[3]&1 == flagLittleEndian
	size = int(int32(readUint32(hdr[4:], little)))
	if size < packetHeaderSize {
		return 0, 0, false, fmt.Errorf("invalid lsapi packet length: %d", size)
	}
	_, _ = r.Discard(packetHeaderSize)
	return kind, size - packetHeaderSize, little, nil
}

func readResponseHeaders(r *bufio.Reader, size int, little bool, add func([]byte, []byte)) (int, error) {
	if size < 8 || size > maxHeaderSize {
		return 0, fmt.Errorf("invalid lsapi response header length: %d", size)
	}
	if size > r.Size() {
		// Most responses fit entirely in the connection buffer. Only large
		// headers need their own contiguous storage for parsing.
		b := make([]byte, size)
		if _, err := io.ReadFull(r, b); err != nil {
			return 0, err
		}
		return parseResponseHeaders(b, little, add)
	}
	b, err := r.Peek(size)
	if err != nil {
		return 0, err
	}
	status, err := parseResponseHeaders(b, little, add)
	_, _ = r.Discard(size)
	return status, err
}

func readResponseBody(r *bufio.Reader, size int, write func([]byte) error) error {
	for size > 0 {
		n := r.Buffered()
		if n == 0 {
			if _, err := r.Peek(1); err != nil {
				return err
			}
			n = r.Buffered()
		}
		// Consume available data before refilling, so a large frame doesn't
		// make bufio move unread bytes just to satisfy a full-buffer peek.
		n = min(size, n)
		b, _ := r.Peek(n)
		if err := write(b); err != nil {
			return err
		}
		_, _ = r.Discard(n)
		size -= n
	}
	return nil
}

func readUint32(b []byte, little bool) uint32 {
	if little {
		return binary.LittleEndian.Uint32(b)
	}
	return binary.BigEndian.Uint32(b)
}

func parseResponseHeaders(raw []byte, little bool, add func([]byte, []byte)) (int, error) {
	count := readUint32(raw[:4], little)
	status := int(readUint32(raw[4:8], little))
	if status < 100 || status > 599 {
		status = http.StatusOK
	}
	if count > uint32((len(raw)-8)/2) {
		return 0, errors.New("invalid lsapi response header count")
	}
	lensEnd := 8 + int(count)*2
	lens, lines := raw[8:lensEnd], raw[lensEnd:]
	for len(lens) > 0 {
		var n int
		if little {
			n = int(binary.LittleEndian.Uint16(lens))
		} else {
			n = int(binary.BigEndian.Uint16(lens))
		}
		if n > len(lines) {
			return 0, errors.New("truncated lsapi response header")
		}
		line := lines[:n]
		lens, lines = lens[2:], lines[n:]
		for len(line) > 0 {
			end := line[len(line)-1]
			if end != 0 && end != '\r' && end != '\n' {
				break
			}
			line = line[:len(line)-1]
		}
		if k, v, ok := bytes.Cut(line, []byte(":")); ok {
			if k = bytes.TrimSpace(k); len(k) != 0 {
				add(k, bytes.TrimSpace(v))
			}
		}
	}
	return status, nil
}
