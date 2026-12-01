package lsapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/valyala/fasthttp"

	"golitespeed/internal/php"
)

func TestLSAPIClientExecute(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "lsphp.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		var hdr [8]byte
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			return
		}
		totalLen := int(binary.LittleEndian.Uint32(hdr[4:8]))
		if totalLen > 8 {
			_, _ = io.CopyN(io.Discard, conn, int64(totalLen-8))
		}

		// Official lsapi_resp_info: cntHeaders(2), status(200), uint16 lens, header strings
		h1 := "Content-Type: text/plain\x00"
		h2 := "X-Powered-By: lsphp\x00"
		var respHdr bytes.Buffer
		_ = binary.Write(&respHdr, binary.LittleEndian, int32(2))
		_ = binary.Write(&respHdr, binary.LittleEndian, int32(200))
		_ = binary.Write(&respHdr, binary.LittleEndian, uint16(len(h1)))
		_ = binary.Write(&respHdr, binary.LittleEndian, uint16(len(h2)))
		respHdr.WriteString(h1)
		respHdr.WriteString(h2)
		_ = writePacket(conn, pktRespHeader, respHdr.Bytes())

		_ = writePacket(conn, pktRespStream, []byte("hello from lsapi"))
		_ = writePacket(conn, pktRespEnd, nil)
	}()

	client := NewClient(4, 5*time.Second)
	defer client.Close()

	req := httptest.NewRequest(http.MethodGet, "http://example.com/index.php", nil)
	rec := httptest.NewRecorder()

	err = client.Execute(context.Background(), rec, php.Request{
		Socket:       sockPath,
		ScriptFile:   "/var/www/index.php",
		DocumentRoot: "/var/www",
		ScriptName:   "/index.php",
		HTTPRequest:  req,
	})
	if err != nil {
		t.Fatalf("lsapi execute failed: %v", err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "hello from lsapi" {
		t.Fatalf("unexpected response: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Powered-By") != "lsphp" {
		t.Fatalf("expected X-Powered-By=lsphp, got %q", rec.Header().Get("X-Powered-By"))
	}
}

func TestExecuteFastHTTPReusesConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client := NewClient(1, 3*time.Second)
	defer client.Close()

	requestBodies := []string{"first request", "next request"}
	responseBodies := [][]byte{bytes.Repeat([]byte("large response\n"), 4096), []byte("next response")}
	peerErr := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			peerErr <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		for i, body := range requestBodies {
			if err := readTestPOST(conn, body); err != nil {
				peerErr <- err
				return
			}
			// A big-endian response with duplicate cookies and an ignored stderr frame.
			headers := []string{"content-type: text/plain\x00", "Set-Cookie: first=1\x00", "Set-Cookie: second=2\x00"}
			raw := binary.BigEndian.AppendUint32(nil, uint32(len(headers)))
			raw = binary.BigEndian.AppendUint32(raw, http.StatusCreated)
			for _, h := range headers {
				raw = binary.BigEndian.AppendUint16(raw, uint16(len(h)))
			}
			for _, h := range headers {
				raw = append(raw, h...)
			}
			response := appendBigEndianTestFrame(nil, pktReqReceived, nil)
			response = appendBigEndianTestFrame(response, pktRespHeader, raw)
			response = appendBigEndianTestFrame(response, pktStderrStream, []byte("a warning"))
			response = appendBigEndianTestFrame(response, pktRespStream, responseBodies[i])
			response = appendBigEndianTestFrame(response, pktRespEnd, nil)
			if _, err := conn.Write(response); err != nil {
				peerErr <- err
				return
			}
		}
		peerErr <- nil
	}()

	var ctx fasthttp.RequestCtx
	ctx.Request.SetRequestURI("http://example.test:8080/raw.php?q=1")
	ctx.Request.Header.SetMethod(http.MethodPost)
	for i, body := range requestBodies {
		ctx.Response.Reset()
		ctx.Request.SetBodyString(body)
		if err := client.ExecuteFastHTTP(&ctx, ln.Addr().String(), "/var/www/raw.php", "/var/www", "/raw.php"); err != nil {
			t.Fatal(err)
		}
		if ctx.Response.StatusCode() != http.StatusCreated || !bytes.Equal(ctx.Response.Body(), responseBodies[i]) {
			t.Fatalf("request %d: unexpected status %d or body (%d bytes)", i+1, ctx.Response.StatusCode(), len(ctx.Response.Body()))
		}
		if got := string(ctx.Response.Header.ContentType()); got != "text/plain" {
			t.Fatalf("Content-Type = %q", got)
		}
		cookies := ctx.Response.Header.PeekAll("Set-Cookie")
		if len(cookies) != 2 || string(cookies[0]) != "first=1" || string(cookies[1]) != "second=2" {
			t.Fatalf("Set-Cookie = %q", cookies)
		}
	}
	if err := <-peerErr; err != nil {
		t.Fatal(err)
	}
}

func readTestPOST(r io.Reader, wantBody string) error {
	var hdr [44]byte // Packet header and nine request fields.
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	if !bytes.Equal(hdr[:4], []byte{'L', 'S', 1, 0}) {
		return fmt.Errorf("unexpected request header %x", hdr[:4])
	}
	length := int(binary.LittleEndian.Uint32(hdr[4:8]))
	if length < len(hdr) || length > 4096 {
		return fmt.Errorf("unexpected request packet length %d", length)
	}
	pkt := make([]byte, length)
	copy(pkt, hdr[:])
	if _, err := io.ReadFull(r, pkt[len(hdr):]); err != nil {
		return err
	}
	queryOff := int(binary.LittleEndian.Uint32(hdr[24:28]))
	methodOff := int(binary.LittleEndian.Uint32(hdr[28:32]))
	if queryOff < len(hdr) || queryOff > length || !bytes.HasPrefix(pkt[queryOff:], []byte("q=1\x00")) ||
		methodOff < len(hdr) || methodOff > length || !bytes.HasPrefix(pkt[methodOff:], []byte("POST\x00")) {
		return fmt.Errorf("incorrect query/method offsets %d/%d", queryOff, methodOff)
	}
	n := int(binary.LittleEndian.Uint32(hdr[12:16]))
	if n != len(wantBody) {
		return fmt.Errorf("incorrect POST body length %d", n)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return err
	}
	if string(body) != wantBody {
		return fmt.Errorf("POST body = %q, want %q", body, wantBody)
	}
	return nil
}

func appendBigEndianTestFrame(dst []byte, kind byte, payload []byte) []byte {
	dst = append(dst, 'L', 'S', kind, 1)
	dst = binary.BigEndian.AppendUint32(dst, uint32(8+len(payload)))
	return append(dst, payload...)
}

func writePacket(w io.Writer, kind byte, payload []byte) error {
	hdr := [8]byte{'L', 'S', kind, 0}
	binary.LittleEndian.PutUint32(hdr[4:], uint32(len(hdr)+len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

func TestSocketPoolWaitsAtCapacity(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client := NewClientWithSocketLimits(32, time.Second, map[string]int{ln.Addr().String(): 1})
	defer client.Close()
	pool := client.getPool(ln.Addr().String())
	ctx := context.Background()
	conn, _, err := pool.acquire(ctx, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if extra, _, err := pool.acquire(ctx, time.Now().Add(10*time.Millisecond)); !errors.Is(err, context.DeadlineExceeded) {
		if extra != nil {
			pool.release(extra, false)
		}
		pool.release(conn, false)
		t.Fatalf("acquire at capacity returned %v, want deadline error", err)
	}
	pool.release(conn, true)
	next, reused, err := pool.acquire(ctx, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.release(next, false)
	if !reused || next != conn {
		t.Fatal("the next lease didn't reuse the warm socket")
	}
	waiting := make(chan error, 1)
	go func() {
		lease, _, err := pool.acquire(ctx, time.Now().Add(time.Second))
		if lease != nil {
			pool.release(lease, false)
		}
		waiting <- err
	}()
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-waiting; !errors.Is(err, errPoolClosed) {
		t.Fatalf("acquire during shutdown returned %v, want closed pool", err)
	}
}

func TestFastRequestPacketHeaders(t *testing.T) {
	var req fasthttp.Request
	const request = "POST /app.php?q=1 HTTP/1.0\r\nHost: example.test:8080\r\n" +
		"Cookie: token=abc\r\nAuthorization: Basic YTpi\r\nContent-Type: application/x-www-form-urlencoded\r\n" +
		"X-Request-Id: example\r\nProxy: invalid\r\nContent-Length: 3\r\n\r\na=b"
	if err := req.Read(bufio.NewReader(strings.NewReader(request))); err != nil {
		t.Fatal(err)
	}
	var ctx fasthttp.RequestCtx
	ctx.Init(&req, &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 1234}, nil)
	pkt, err := buildFastHTTPPacket(nil, &ctx, "/var/www/app.php", "/var/www", "/app.php", len(req.Body()))
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	rawStart := len(pkt) - int(le.Uint32(pkt[8:12]))
	unknown := int(le.Uint32(pkt[32:36]))
	if unknown != 1 {
		t.Fatalf("want only X-Request-Id in the unknown index, got %d entries", unknown)
	}
	index := rawStart - 16*unknown - 152
	raw := pkt[rawStart:]
	for i, want := range map[int]string{4: "Basic YTpi", 6: "application/x-www-form-urlencoded", 7: "3", 8: "token=abc", 10: "example.test:8080"} {
		length := int(le.Uint16(pkt[index+2*i:]))
		off := int(le.Uint32(pkt[index+52+4*i:]))
		if off == 0 || string(raw[off:off+length]) != want {
			t.Errorf("slot %d: want %q, got %q", i, want, raw[off:off+length])
		}
	}
	u := pkt[rawStart-16:]
	name, value := int(le.Uint32(u)), int(le.Uint32(u[8:]))
	if string(raw[name:name+int(le.Uint32(u[4:]))]) != "X-Request-Id" || string(raw[value:value+int(le.Uint32(u[12:]))]) != "example" {
		t.Fatal("custom header did not survive the wire index")
	}
	env := make(map[string]string)
	i := 48 // Fixed request header and empty special-env terminator.
	for range le.Uint32(pkt[36:40]) {
		k := int(binary.BigEndian.Uint16(pkt[i:]))
		v := int(binary.BigEndian.Uint16(pkt[i+2:]))
		i += 4
		env[string(pkt[i:i+k-1])] = string(pkt[i+k : i+k+v-1])
		i += k + v
	}
	for key, want := range map[string]string{
		"REMOTE_ADDR": "192.0.2.1", "REMOTE_PORT": "1234", "SERVER_PROTOCOL": "HTTP/1.0",
		"SERVER_NAME": "example.test", "SERVER_PORT": "8080", "REQUEST_URI": "/app.php?q=1",
	} {
		if env[key] != want {
			t.Errorf("%s: got %q, want %q", key, env[key], want)
		}
	}
}

func BenchmarkBuildFastHTTPPacket(b *testing.B) {
	var ctx fasthttp.RequestCtx
	ctx.Request.SetRequestURI("http://example.test:8080/raw.php")
	buf := make([]byte, 0, 1024)
	_ = ctx.URI()
	b.ReportAllocs()
	for b.Loop() {
		var err error
		buf, err = buildFastHTTPPacket(buf, &ctx, "/var/www/raw.php", "/var/www", "/raw.php", 0)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLSAPIExecuteFastHTTP(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"Raw", 32},
		{"HTML", 32 * 1024},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			defer ln.Close()
			client := NewClient(32, 5*time.Second)
			defer client.Close()
			socket := ln.Addr().String()
			response := appendBigEndianTestFrame(nil, pktRespStream, bytes.Repeat([]byte("x"), tc.size))
			response = appendBigEndianTestFrame(response, pktRespEnd, nil)
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					go func() {
						defer conn.Close()
						r := bufio.NewReader(conn)
						var hdr [16]byte
						for {
							if _, err := io.ReadFull(r, hdr[:]); err != nil {
								return
							}
							size := int(binary.LittleEndian.Uint32(hdr[4:8])) + int(binary.LittleEndian.Uint32(hdr[12:16]))
							if _, err := r.Discard(size - len(hdr)); err != nil {
								return
							}
							if _, err := conn.Write(response); err != nil {
								return
							}
						}
					}()
				}
			}()
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				var ctx fasthttp.RequestCtx
				ctx.Request.Header.SetHost("example.test:8080")
				for pb.Next() {
					ctx.Request.SetRequestURI("/raw.php")
					if err := client.ExecuteFastHTTP(&ctx, socket, "/var/www/raw.php", "/var/www", "/raw.php"); err != nil {
						b.Error(err)
						return
					}
					if len(ctx.Response.Body()) != tc.size {
						b.Error("incorrect response size")
						return
					}
					ctx.Response.Reset()
				}
			})
		})
	}
}
