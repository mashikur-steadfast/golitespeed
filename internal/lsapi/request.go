package lsapi

import (
	"encoding/binary"
	"errors"
	"net"
	"strconv"
	"strings"

	"golitespeed/internal/php"
)

const (
	reqHeaderFixedSize = packetHeaderSize + 9*4 + 4 // Includes the empty special-env terminator.
	httpHeaderIndexLen = 152                        // uint16[25] + 2 pad + int32[25]
	headerOffsetsStart = 52
	unknownHeaderSize  = 16 // name offset, name length, value offset, value length (all int32).
)

// Standard header slots from lsapidef.h. The SAPI reads cookies, auth, and
// content type from this table when initializing the PHP request.
var headerSlots = map[string]int{
	"Accept": 0, "Accept-Charset": 1, "Accept-Encoding": 2, "Accept-Language": 3,
	"Authorization": 4, "Connection": 5, "Content-Type": 6, "Content-Length": 7,
	"Cookie": 8, "Cookie2": 9, "Host": 10, "Pragma": 11, "Referer": 12, "User-Agent": 13,
	"Cache-Control": 14, "If-Modified-Since": 15, "If-Match": 16, "If-None-Match": 17,
	"If-Range": 18, "If-Unmodified-Since": 19, "Keep-Alive": 20, "Range": 21,
	"X-Forwarded-For": 22, "Via": 23, "Transfer-Encoding": 24,
}

type cgiRequest struct {
	scriptFile, scriptName, documentRoot string
	method, uri, query, protocol         string
	host, remoteAddr, remotePort         string
	tls                                  bool
}

type headerOffset struct{ name, nameLen, value, valueLen uint32 }

type requestPacket struct {
	b                []byte
	unknown          [8]headerOffset
	overflow         []headerOffset
	nUnknown         int
	index, httpStart int
	envs             uint32
	large            bool
}

func newRequestPacket(buf []byte, r cgiRequest) requestPacket {
	if cap(buf) < reqHeaderFixedSize {
		buf = make([]byte, reqHeaderFixedSize, 1024)
	} else {
		buf = buf[:reqHeaderFixedSize]
		clear(buf)
	}
	p := requestPacket{b: buf}
	p.addEnv("GATEWAY_INTERFACE", "CGI/1.1")
	// Reuse the NUL-terminated CGI values as LSAPI's fixed request strings.
	p.setOffset(16, "SCRIPT_FILENAME", r.scriptFile)
	p.setOffset(20, "SCRIPT_NAME", r.scriptName)
	p.setOffset(24, "QUERY_STRING", r.query)
	p.setOffset(28, "REQUEST_METHOD", r.method)
	p.addEnv("DOCUMENT_ROOT", r.documentRoot)
	p.addEnv("REQUEST_URI", r.uri)
	p.addEnv("SERVER_PROTOCOL", r.protocol)
	p.addEnv("SERVER_SOFTWARE", "GoLiteSpeed/0.1")
	serverName, serverPort := splitHost(r.host, r.tls)
	p.addEnv("SERVER_NAME", serverName)
	p.addEnv("SERVER_PORT", serverPort)
	p.addEnv("REMOTE_ADDR", r.remoteAddr)
	p.addEnv("REMOTE_PORT", r.remotePort)
	if r.tls {
		p.addEnv("HTTPS", "on")
	}
	// Terminate and align the normal env block. HTTP header offsets are
	// relative to the raw HTTP region; reserve offset zero for "absent".
	p.index = (len(p.b) + 4 + 7) &^ 7
	p.httpStart = p.index + httpHeaderIndexLen
	if p.httpStart+1 > maxHeaderSize {
		p.large = true
	} else {
		p.b = append(p.b, make([]byte, p.httpStart+1-len(p.b))...)
	}
	return p
}

func (p *requestPacket) setOffset(field int, key, value string) {
	offset := p.addEnv(key, value)
	binary.LittleEndian.PutUint32(p.b[field:field+4], uint32(offset))
}

func (p *requestPacket) addEnv(key, value string) int {
	if p.large || len(value) >= 65535 || len(p.b)+len(key)+len(value)+6 > maxHeaderSize {
		p.large = true
		return 0
	}
	p.envs++
	k, v := len(key)+1, len(value)+1
	off := len(p.b) + 4 + k
	b := append(p.b, byte(k>>8), byte(k), byte(v>>8), byte(v))
	b = append(b, key...)
	b = append(b, 0)
	b = append(b, value...)
	p.b = append(b, 0)
	return off
}

func (p *requestPacket) addHeader(name, value string) {
	if p.large || strings.EqualFold(name, "Proxy") { // CGI must not import HTTP_PROXY from a client.
		return
	}
	slot, known := headerSlots[name]
	le := binary.LittleEndian
	nameOff := len(p.b) - p.httpStart
	valueOff := nameOff + len(name) + 2
	length := len(value)
	var previous []byte
	if known {
		off := int(le.Uint32(p.b[p.index+headerOffsetsStart+slot*4:]))
		if off != 0 {
			n := int(le.Uint16(p.b[p.index+slot*2:]))
			previous = p.b[p.httpStart+off : p.httpStart+off+n]
			length += n + 2
		}
	}
	extra := p.nUnknown
	if !known {
		extra++
	}
	if (known && length > 65535) || p.httpStart+valueOff+length+2+extra*unknownHeaderSize > maxHeaderSize {
		p.large = true
		return
	}
	b := append(p.b, name...)
	b = append(b, ':', ' ')
	if previous != nil {
		b = append(b, previous...)
		if name == "Cookie" {
			b = append(b, ';', ' ')
		} else {
			b = append(b, ',', ' ')
		}
	}
	b = append(b, value...)
	p.b = append(b, '\r', '\n')
	if known {
		le.PutUint16(p.b[p.index+slot*2:], uint16(length))
		le.PutUint32(p.b[p.index+headerOffsetsStart+slot*4:], uint32(valueOff))
	} else {
		h := headerOffset{uint32(nameOff), uint32(len(name)), uint32(valueOff), uint32(length)}
		if p.nUnknown < len(p.unknown) {
			p.unknown[p.nUnknown] = h
		} else {
			p.overflow = append(p.overflow, h)
		}
		p.nUnknown++
	}
}

func (p *requestPacket) finish(bodyLen int) ([]byte, error) {
	if p.large {
		return p.b, errors.New("lsapi request headers too large")
	}
	if bodyLen > 0 {
		var digits [20]byte
		p.addHeader("Content-Length", b2s(strconv.AppendInt(digits[:0], int64(bodyLen), 10)))
		if p.large {
			return p.b, errors.New("lsapi request headers too large")
		}
	}
	httpLen := len(p.b) - p.httpStart
	le := binary.LittleEndian
	if p.nUnknown != 0 {
		// Make space for unknown-header metadata. All header offsets are
		// relative to the moved region, so their values need no adjustment.
		n := p.nUnknown * unknownHeaderSize
		b := append(p.b, make([]byte, n)...)
		copy(b[p.httpStart+n:], b[p.httpStart:p.httpStart+httpLen])
		for i := range p.nUnknown {
			var h headerOffset
			if i < len(p.unknown) {
				h = p.unknown[i]
			} else {
				h = p.overflow[i-len(p.unknown)]
			}
			dst := b[p.httpStart+i*unknownHeaderSize:]
			le.PutUint32(dst, h.name)
			le.PutUint32(dst[4:], h.nameLen)
			le.PutUint32(dst[8:], h.value)
			le.PutUint32(dst[12:], h.valueLen)
		}
		p.b = b
	}
	b := p.b
	b[0], b[1], b[2], b[3] = lsapiMagic0, lsapiMagic1, pktBeginRequest, flagLittleEndian
	le.PutUint32(b[4:8], uint32(len(b)))
	le.PutUint32(b[8:12], uint32(httpLen))
	le.PutUint32(b[12:16], uint32(bodyLen))
	le.PutUint32(b[32:36], uint32(p.nUnknown))
	le.PutUint32(b[36:40], p.envs)
	return b, nil
}

func splitHost(host string, tls bool) (string, string) {
	port := "80"
	if tls {
		port = "443"
	}
	if strings.HasPrefix(host, "[") {
		if end := strings.IndexByte(host, ']'); end > 0 {
			if end+1 == len(host) {
				return host[1:end], port
			}
			if host[end+1] == ':' {
				return host[1:end], host[end+2:]
			}
		}
	} else if name, explicit, ok := strings.Cut(host, ":"); ok && strings.IndexByte(explicit, ':') < 0 {
		return name, explicit
	}
	return host, port
}

func buildRequestPacket(buf []byte, req php.Request, bodyLen int) ([]byte, error) {
	r := req.HTTPRequest
	remoteAddr, remotePort, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || remoteAddr == "" {
		remoteAddr, remotePort = "127.0.0.1", "0"
	}
	requestURI := r.RequestURI
	if requestURI == "" || requestURI[0] != '/' {
		requestURI = r.URL.RequestURI()
	}
	p := newRequestPacket(buf, cgiRequest{
		scriptFile: req.ScriptFile, scriptName: req.ScriptName, documentRoot: req.DocumentRoot,
		method: r.Method, uri: requestURI, query: r.URL.RawQuery, protocol: r.Proto,
		host: r.Host, remoteAddr: remoteAddr, remotePort: remotePort, tls: r.TLS != nil,
	})
	p.addHeader("Host", r.Host)
	for name, values := range r.Header {
		switch name {
		case "Host", "Content-Length", "Transfer-Encoding":
			continue // The request authority and decoded body determine these.
		case "Cookie":
			p.addHeader(name, strings.Join(values, "; "))
		default:
			p.addHeader(name, strings.Join(values, ", "))
		}
	}
	return p.finish(bodyLen)
}
