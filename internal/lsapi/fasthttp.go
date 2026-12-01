package lsapi

import (
	"context"
	"errors"
	"net"
	"strconv"
	"unsafe"

	"github.com/valyala/fasthttp"
)

// b2s borrows data only until the request packet has copied it.
func b2s(b []byte) string {
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// ExecuteFastHTTP executes PHP over LSAPI without adapting the request to net/http.
// It writes the script's response directly to ctx.Response.
func (c *Client) ExecuteFastHTTP(ctx *fasthttp.RequestCtx, socket, scriptFile, docRoot, scriptName string) error {
	if socket == "" {
		return errors.New("no lsphp socket configured")
	}

	body := ctx.Request.Body()
	resp := &ctx.Response
	resp.ResetBody()
	return c.execute(context.Background(), socket, b2s(ctx.Method()), body, func(buf []byte) ([]byte, error) {
		return buildFastHTTPPacket(buf, ctx, scriptFile, docRoot, scriptName, len(body))
	}, responseSink{
		addHeader: resp.Header.AddBytesKV,
		setStatus: resp.SetStatusCode,
		writeBody: func(b []byte) error {
			resp.AppendBody(b)
			return nil
		},
	})
}

func buildFastHTTPPacket(buf []byte, ctx *fasthttp.RequestCtx, scriptFile, docRoot, scriptName string, bodyLen int) ([]byte, error) {
	uri := ctx.URI()
	h := &ctx.Request.Header
	host := b2s(h.Host())
	if len(host) == 0 {
		host = b2s(uri.Host())
	}
	remoteIP, remotePort := "127.0.0.1", "0"
	if addr, ok := ctx.RemoteAddr().(*net.TCPAddr); ok {
		if ap := addr.AddrPort(); ap.IsValid() {
			var ip [64]byte
			var port [5]byte
			remoteIP = b2s(ap.Addr().Unmap().AppendTo(ip[:0]))
			remotePort = b2s(strconv.AppendUint(port[:0], uint64(ap.Port()), 10))
		}
	}

	p := newRequestPacket(buf, cgiRequest{
		scriptFile: scriptFile, scriptName: scriptName, documentRoot: docRoot,
		method: b2s(h.Method()), uri: b2s(h.RequestURI()), query: b2s(uri.QueryString()), protocol: b2s(h.Protocol()),
		host: host, remoteAddr: remoteIP, remotePort: remotePort, tls: ctx.IsTLS(),
	})
	p.addHeader("Host", host)
	h.VisitAll(func(key, value []byte) {
		name := b2s(key)
		switch name {
		case "Host", "Content-Length", "Transfer-Encoding":
			return
		}
		p.addHeader(name, b2s(value))
	})
	return p.finish(bodyLen)
}
